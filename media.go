package remotecontrol

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // Decodes GIF cover art.
	"image/jpeg"
	_ "image/png" // Decodes PNG cover art.
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // Decodes WebP cover art.
)

const (
	playerTimeout = time.Second
	// Longer than artFetchTimeout, so a slow fetch is not repeated.
	artRetryDelay = 10 * time.Second

	// artSize is the longest side of the cover art apps get, which is sent with every reading.
	artSize      = 256
	maxArtPixels = 32 << 20
)

// Media is the player an app's screen shows and controls. Without one, only Available
// matters.
type Media struct {
	Available bool `json:"available"`
	// ID tells an action which player to control.
	ID           string `json:"id"`
	Playing      bool   `json:"playing"`
	Player       string `json:"player"`
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	Album        string `json:"album"`
	HasArt       bool   `json:"has_art"`
	Art          string `json:"art"`
	CanPlayPause bool   `json:"can_play_pause"`
	CanNext      bool   `json:"can_next"`
	CanPrevious  bool   `json:"can_previous"`
}

// playerState is a player's answer to a query.
type playerState struct {
	status string
	props  map[string]dbus.Variant
}

// playerStates asks every player at once, so one that hangs doesn't hide the others.
func (m *MPRIS) playerStates(ctx context.Context) (map[string]playerState, error) {
	ctx, cancel := context.WithTimeout(ctx, playerTimeout)
	defer cancel()
	players, err := m.mprisPlayers()
	if err != nil {
		return nil, err
	}
	states := map[string]playerState{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, player := range players {
		// playerctld repeats the state of the other players.
		if player == mprisPrefix+"playerctld" {
			continue
		}
		wg.Go(func() {
			var state playerState
			call := m.conn.Object(player, mprisPath).CallWithContext(ctx, propertiesGetAll, 0, playerIface)
			if call.Store(&state.props) != nil {
				return // It may have just quit.
			}
			state.status, _ = state.props["PlaybackStatus"].Value().(string)
			mu.Lock()
			defer mu.Unlock()
			states[player] = state
		})
	}
	wg.Wait()
	return states, nil
}

// Media returns the player that is playing, or else a paused one. Among equals it stays
// with the one it last returned.
func (m *MPRIS) Media(ctx context.Context) (Media, error) {
	states, err := m.playerStates(ctx)
	if err != nil {
		return Media{}, err
	}
	m.mu.Lock()
	bus, best := "", -1
	for _, player := range slices.Sorted(maps.Keys(states)) {
		rank := slices.Index([]string{"Stopped", "Paused", "Playing"}, states[player].status) * 2
		if player == m.last {
			rank++
		}
		if rank > best || bus == "" {
			best, bus = rank, player
		}
	}
	m.last = bus
	m.mu.Unlock()
	if bus == "" {
		return Media{}, nil
	}

	media := Media{Available: true, ID: bus, Playing: states[bus].status == "Playing"}
	ctx, cancel := context.WithTimeout(ctx, playerTimeout)
	defer cancel()
	var identity dbus.Variant
	if m.conn.Object(bus, mprisPath).CallWithContext(ctx, propertiesGet, 0, mprisIface, "Identity").
		Store(&identity) == nil {
		media.Player, _ = identity.Value().(string)
	}
	var artURL string
	props := states[bus].props
	media.Title, media.Artist, media.Album, artURL = parseMetadata(props["Metadata"])
	media.Art = m.art(artURL)
	media.HasArt = media.Art != ""
	if boolPropertyOrTrue(props, "CanControl") {
		media.CanPlayPause = boolPropertyOrTrue(props, "CanPause")
		if !media.Playing {
			media.CanPlayPause = boolPropertyOrTrue(props, "CanPlay")
		}
		media.CanNext = boolPropertyOrTrue(props, "CanGoNext")
		media.CanPrevious = boolPropertyOrTrue(props, "CanGoPrevious")
	}
	return media, nil
}

// control runs method on the player with this ID.
func (m *MPRIS) control(ctx context.Context, id, method string) error {
	if !strings.HasPrefix(id, mprisPrefix) {
		return invalidArgument(errors.New("expected the ID of a media player"))
	}
	ctx, cancel := context.WithTimeout(ctx, playerTimeout)
	defer cancel()
	return m.conn.Object(id, mprisPath).CallWithContext(ctx, playerIface+"."+method, dbus.FlagNoAutoStart).Err
}

// art returns the cover art at artURL as a small data URL. It loads in the background, so
// it's empty until a later call. A failure is tried again after a while.
func (m *MPRIS) art(artURL string) string {
	if artURL == "" {
		return ""
	}
	key := artURL
	// Some players write every cover to the same file.
	if info, err := os.Stat(fileURIToPath(artURL)); err == nil {
		key += info.ModTime().String()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if key != m.artKey || (m.artData == "" && time.Now().After(m.artRetry)) {
		m.artKey, m.artData, m.artRetry = key, "", time.Now().Add(artRetryDelay)
		go func() {
			_, data, err := fetchArt(artURL)
			if err != nil {
				return
			}
			thumbnail := artThumbnail(data)
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.artKey == key {
				m.artData = thumbnail
			}
		}()
	}
	return m.artData
}

// artThumbnail returns an image as a data URL with sides of at most artSize, or nothing if
// it can't be read.
func artThumbnail(data []byte) string {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > maxArtPixels/config.Height {
		return ""
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	width, height := config.Width, config.Height
	if longest := max(width, height); longest > artSize {
		width, height = max(width*artSize/longest, 1), max(height*artSize/longest, 1)
	}
	// JPEG has no transparency.
	small := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(small, small.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.ApproxBiLinear.Scale(small, small.Bounds(), source, source.Bounds(), draw.Over, nil)
	var out strings.Builder
	out.WriteString("data:image/jpeg;base64,")
	encoder := base64.NewEncoder(base64.StdEncoding, &out)
	if jpeg.Encode(encoder, small, nil) != nil || encoder.Close() != nil {
		return ""
	}
	return out.String()
}
