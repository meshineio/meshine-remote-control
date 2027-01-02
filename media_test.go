package remotecontrol_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/require"

	remotecontrol "github.com/xconnio/remotecontrol-app"
)

// fakePlayer is a media player on a private bus.
type fakePlayer struct {
	mu    sync.Mutex
	name  string
	props map[string]dbus.Variant
	calls []string
	hang  chan struct{} // if set, queries wait for it
}

func (p *fakePlayer) set(name string, value any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.props[name] = dbus.MakeVariant(value)
}

func (p *fakePlayer) called() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *fakePlayer) Get(_, _ string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant(p.name), nil
}

func (p *fakePlayer) GetAll(_ string) (map[string]dbus.Variant, *dbus.Error) {
	p.mu.Lock()
	hang := p.hang
	p.mu.Unlock()
	if hang != nil {
		<-hang
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	props := map[string]dbus.Variant{}
	for name, value := range p.props {
		props[name] = value
	}
	return props, nil
}

func (p *fakePlayer) control(method string) *dbus.Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, method)
	return nil
}

func (p *fakePlayer) PlayPause() *dbus.Error { return p.control("PlayPause") }
func (p *fakePlayer) Next() *dbus.Error      { return p.control("Next") }
func (p *fakePlayer) Previous() *dbus.Error  { return p.control("Previous") }

// privateBus starts a session bus that no real player is on.
func privateBus(t *testing.T) func() *dbus.Conn {
	t.Helper()
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon isn't installed")
	}
	cmd := exec.Command(path, "--session", "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	address, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err)
	return func() *dbus.Conn {
		conn, err := dbus.Connect(strings.TrimSpace(address))
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
}

func startPlayer(t *testing.T, conn *dbus.Conn, name, status string) *fakePlayer {
	t.Helper()
	p := &fakePlayer{name: name, props: map[string]dbus.Variant{"PlaybackStatus": dbus.MakeVariant(status)}}
	const path = "/org/mpris/MediaPlayer2"
	require.NoError(t, conn.Export(p, path, "org.freedesktop.DBus.Properties"))
	require.NoError(t, conn.Export(p, path, "org.mpris.MediaPlayer2.Player"))
	_, err := conn.RequestName("org.mpris.MediaPlayer2."+name, dbus.NameFlagDoNotQueue)
	require.NoError(t, err)
	return p
}

func TestMediaService(t *testing.T) {
	connect := privateBus(t)
	sessions := setupRouterAndConnectSessions(t, 2)
	r := remotecontrol.New(nil, remotecontrol.NewMPRIS(connect()), nil, true)
	require.NoError(t, r.Register(sessions[0]))
	read := func() remotecontrol.Media {
		data, err := call(t, sessions[1], remotecontrol.ProcedureMediaSnapshot, nil)
		require.NoError(t, err)
		var media remotecontrol.Media
		require.NoError(t, json.Unmarshal(data, &media))
		return media
	}
	run := func(procedure string, args ...any) error {
		_, err := call(t, sessions[1], procedure, args)
		return err
	}
	require.Equal(t, remotecontrol.Media{}, read())
	require.Error(t, run(remotecontrol.ProcedureMediaPlayPause))
	require.Error(t, run(remotecontrol.ProcedureMediaPlayPause, "org.freedesktop.DBus"))

	var cover bytes.Buffer
	require.NoError(t, png.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 1000, 500))))
	path := filepath.Join(t.TempDir(), "cover.png")
	require.NoError(t, os.WriteFile(path, cover.Bytes(), 0600))
	radioConn := connect()
	radio := startPlayer(t, radioConn, "radio", "Paused")
	tunes := startPlayer(t, connect(), "tunes", "Playing")
	tunes.set("CanGoPrevious", false)
	tunes.set("Metadata", map[string]dbus.Variant{
		"xesam:title":  dbus.MakeVariant("Song"),
		"xesam:artist": dbus.MakeVariant([]string{"One", "Two"}),
		"xesam:album":  dbus.MakeVariant("Record"),
		"mpris:artUrl": dbus.MakeVariant("file://" + path),
	})
	require.Eventually(t, func() bool { return read().HasArt }, 5*time.Second, 20*time.Millisecond)
	media := read()
	encoded, ok := strings.CutPrefix(media.Art, "data:image/jpeg;base64,")
	require.True(t, ok)
	data, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	require.Equal(t, []int{256, 128}, []int{config.Width, config.Height})
	media.Art = ""
	require.Equal(t, remotecontrol.Media{
		Available: true, ID: "org.mpris.MediaPlayer2.tunes", Playing: true,
		Player: "tunes", Title: "Song", Artist: "One, Two", Album: "Record",
		HasArt: true, CanPlayPause: true, CanNext: true,
	}, media)

	// A new cover in the same file replaces the old one, and a broken one is dropped.
	require.NoError(t, os.WriteFile(path, []byte("unfinished"), 0600))
	require.Eventually(t, func() bool { return !read().HasArt }, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, os.WriteFile(path, cover.Bytes(), 0600))
	require.Eventually(t, func() bool { return read().HasArt }, 5*time.Second, 20*time.Millisecond)

	// Players that hang or repeat others don't get in the way.
	release := make(chan struct{})
	frozen := startPlayer(t, connect(), "frozen", "Playing")
	frozen.mu.Lock()
	frozen.hang = release
	frozen.mu.Unlock()
	startPlayer(t, connect(), "playerctld", "Playing")
	media = read()
	require.Equal(t, "Song", media.Title)
	require.NotEmpty(t, media.Player)
	frozen.set("PlaybackStatus", "Stopped")
	close(release)

	// An action reaches the player on screen, even after another one starts.
	tunes.set("PlaybackStatus", "Paused")
	id := read().ID
	require.Equal(t, "org.mpris.MediaPlayer2.tunes", id)
	radio.set("PlaybackStatus", "Playing")
	require.Equal(t, "radio", read().Player)
	require.NoError(t, run(remotecontrol.ProcedureMediaPlayPause, id))
	require.NoError(t, run(remotecontrol.ProcedureMediaNext, id))
	require.NoError(t, run(remotecontrol.ProcedureMediaPrevious, id))
	require.Equal(t, []string{"PlayPause", "Next", "Previous"}, tunes.called())
	require.Empty(t, radio.called())

	media = read()
	require.Equal(t, "radio", media.Player)
	require.False(t, media.HasArt)
	radio.set("CanControl", false)
	require.False(t, read().CanPlayPause)
	require.NoError(t, radioConn.Close())
	require.Eventually(t, func() bool { return read().Player == "tunes" }, 5*time.Second, 20*time.Millisecond)
}

func TestFetchArtReadsOnlyFiles(t *testing.T) {
	for _, path := range []string{"/dev/zero", t.TempDir()} {
		_, _, err := remotecontrol.FetchArt("file://" + path)
		require.Error(t, err)
	}
}

func TestArtThumbnailRejectsOtherFiles(t *testing.T) {
	require.Empty(t, remotecontrol.ArtThumbnail([]byte("root:x:0:0")))
	require.Empty(t, remotecontrol.ArtThumbnail(nil))
}
