package remotecontrol

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/jfreymuth/pulse/proto"
	log "github.com/sirupsen/logrus"

	"github.com/xconnio/deskconn/appkit"
	"github.com/xconnio/remotecontrol-app/internal/provider"
	"github.com/xconnio/xconn/bindings/go"
	"github.com/xconnio/xconn/bindings/go/protocol"
)

// IDs of the apps that are referred to outside their definition.
const (
	screenAppID      = "screen"
	brightnessAppID  = "brightness"
	mediaPlayerAppID = "media-player"
)

// ProcedureKeyExchange is this app's own key exchange. Every other procedure here is
// end-to-end encrypted with the keys it derives.
const ProcedureKeyExchange = "com.deskconn.remotecontrol.key.exchange"

const (
	ProcedureDescribe            = "com.deskconn.remotecontrol.runtime.describe"
	ProcedureVolumeProperty      = "com.deskconn.remotecontrol.audio.volume.property"
	ProcedureBrightnessProperty  = "com.deskconn.remotecontrol.screen.brightness.property"
	ProcedureLockSnapshot        = "com.deskconn.remotecontrol.screen.lock.snapshot"
	ProcedureLockMethod          = "com.deskconn.remotecontrol.screen.lock.method"
	ProcedureMuteProperty        = "com.deskconn.remotecontrol.audio.mute.property"
	ProcedureMuteMethod          = "com.deskconn.remotecontrol.audio.mute.method"
	ProcedureUnmuteMethod        = "com.deskconn.remotecontrol.audio.unmute.method"
	ProcedureMediaSnapshot       = "com.deskconn.remotecontrol.mpris.media.snapshot"
	ProcedureMediaPlayPause      = "com.deskconn.remotecontrol.mpris.playpause.method"
	ProcedureMediaNext           = "com.deskconn.remotecontrol.mpris.next.method"
	ProcedureMediaPrevious       = "com.deskconn.remotecontrol.mpris.previous.method"
	ProcedureScreenBrightnessGet = "com.deskconn.remotecontrol.screen.brightness.get"
	ProcedureScreenBrightnessSet = "com.deskconn.remotecontrol.screen.brightness.set"
	ProcedureScreenLock          = "com.deskconn.remotecontrol.screen.lock"
	ProcedureScreenIsLocked      = "com.deskconn.remotecontrol.screen.islocked"

	ProcedureWallpaperGet      = "com.deskconn.remotecontrol.wallpaper.get"
	ProcedureWallpaperChecksum = "com.deskconn.remotecontrol.wallpaper.checksum"

	ProcedureMPRISPlayers   = "com.deskconn.remotecontrol.mpris.players"
	ProcedureMPRISPlayPause = "com.deskconn.remotecontrol.mpris.playpause"
	ProcedureMPRISPlay      = "com.deskconn.remotecontrol.mpris.play"
	ProcedureMPRISPause     = "com.deskconn.remotecontrol.mpris.pause"
	ProcedureMPRISNext      = "com.deskconn.remotecontrol.mpris.next"
	ProcedureMPRISPrevious  = "com.deskconn.remotecontrol.mpris.previous"

	ProcedureAudioMute       = "com.deskconn.remotecontrol.audio.mute"
	ProcedureAudioUnmute     = "com.deskconn.remotecontrol.audio.unmute"
	ProcedureAudioToggleMute = "com.deskconn.remotecontrol.audio.togglemute"
	ProcedureAudioIsMuted    = "com.deskconn.remotecontrol.audio.ismuted"

	ProcedureScreenshot           = "com.deskconn.remotecontrol.screenshot"
	ProcedureScreenshotPermission = "com.deskconn.remotecontrol.screenshot.permission"

	ProcedurePrinterList  = "com.deskconn.remotecontrol.printer.list"
	ProcedurePrinterPrint = "com.deskconn.remotecontrol.printer.print"
)

// RemoteControl serves the machine's remote-control apps: screen brightness, lock and
// wallpaper, screenshots, media players (MPRIS), audio and printing.
//
// It registers them with deskconnd and serves each app's procedures while the app is
// enabled. They're end-to-end encrypted with the keys of this app's own key exchange
// (ProcedureKeyExchange): every procedure takes its request as a single encrypted JSON
// argument, empty or absent when it has none, and returns a single encrypted JSON result.
type RemoteControl struct {
	volume, brightness *provider.Property[int]
	muted              *provider.Property[bool]
	screen             *Screen
	mpris              *MPRIS
	audio              *Audio
	printer            *Printer
	enc                *appkit.Encryption
	desktop            bool

	mu      sync.Mutex
	session *xconn.Session
	// regs are the registered procedures, by URI.
	regs map[string]xconn.RegisterResponse
}

// New returns a RemoteControl; screen, mpris and audio are only used when desktop is set.
func New(screen *Screen, mpris *MPRIS, audio *Audio, desktop bool) *RemoteControl {
	return &RemoteControl{
		volume: provider.NewInteger(0, 100, audio.Volume, audio.SetVolume),
		muted:  provider.NewBoolean(audio.IsMuted, audio.SetMute),
		brightness: provider.NewInteger(0, 100, screen.GetBrightness, func(value int) error {
			_, err := screen.SetBrightness(value)
			return err
		}),
		screen:  screen,
		mpris:   mpris,
		audio:   audio,
		printer: NewPrinter(),
		enc:     appkit.NewEncryption(),
		desktop: desktop,
	}
}

// app is one app as deskconnd's ProcedureAppRegister takes it, with its procedures.
type app struct {
	ID          string                    `json:"id"`
	Name        string                    `json:"name"`
	KeyExchange string                    `json:"key_exchange"`
	DefaultOff  bool                      `json:"default_off,omitempty"`
	procedures  map[string]appkit.Handler `json:"-"`
}

func (r *RemoteControl) apps() []*app {
	apps := []*app{{ID: "printer", Name: "Printer", procedures: map[string]appkit.Handler{
		ProcedurePrinterList:  r.printer.listPrinters,
		ProcedurePrinterPrint: r.printer.print,
	}}}

	// Display-related apps depend on a session D-Bus connection (screen, MPRIS) or
	// PulseAudio (audio), neither of which is available on a headless server.
	if r.desktop {
		apps = append(apps,
			&app{ID: screenAppID, Name: "Screen", procedures: map[string]appkit.Handler{
				ProcedureScreenLock:        r.screenLock,
				ProcedureScreenIsLocked:    r.screenIsLocked,
				ProcedureLockMethod:        methodHandler(r.screen.Lock),
				ProcedureWallpaperGet:      r.wallpaperGet,
				ProcedureWallpaperChecksum: r.wallpaperChecksum,
			}},
			// Off until an owner or admin enables it: it shows what's on the screen.
			&app{ID: "screenshot", Name: "Screenshot", DefaultOff: true, procedures: map[string]appkit.Handler{
				ProcedureScreenshot:           r.screenshot,
				ProcedureScreenshotPermission: r.screenshotPermission,
			}},
			&app{ID: mediaPlayerAppID, Name: "Media Player", procedures: map[string]appkit.Handler{
				ProcedureMPRISPlayers:   r.listPlayers,
				ProcedureMPRISPlayPause: r.playerAction(r.mpris.PlayPause, r.mpris.PlayPausePlayer),
				ProcedureMPRISPlay:      r.playerAction(r.mpris.Play, r.mpris.PlayPlayer),
				ProcedureMPRISPause:     r.playerAction(r.mpris.Pause, r.mpris.PausePlayer),
				ProcedureMPRISNext:      r.playerAction(r.mpris.Next, r.mpris.NextPlayer),
				ProcedureMPRISPrevious:  r.playerAction(r.mpris.Previous, r.mpris.PreviousPlayer),
				ProcedureMediaSnapshot: func(ctx context.Context, _ []byte) (any, error) {
					return r.mpris.Media(ctx)
				},
				ProcedureMediaPlayPause: r.controlMedia("PlayPause"),
				ProcedureMediaNext:      r.controlMedia("Next"),
				ProcedureMediaPrevious:  r.controlMedia("Previous"),
			}},
			&app{ID: "audio-volume", Name: "Audio Volume", procedures: map[string]appkit.Handler{
				ProcedureVolumeProperty: propertyHandler(r.volume),
			}},
			&app{ID: "audio", Name: "Audio", procedures: map[string]appkit.Handler{
				ProcedureAudioMute:       r.audioMute,
				ProcedureAudioUnmute:     r.audioUnmute,
				ProcedureAudioToggleMute: r.audioToggleMute,
				ProcedureAudioIsMuted:    r.audioIsMuted,
				ProcedureMuteProperty:    propertyHandler(r.muted),
				ProcedureMuteMethod:      methodHandler(func() error { return r.setMuted(true) }),
				ProcedureUnmuteMethod:    methodHandler(func() error { return r.setMuted(false) }),
			}},
		)
		// Some desktops, such as Xfce, can lock the screen but not tell whether it is locked.
		if r.screen.ReportsLocked() {
			for _, a := range apps {
				if a.ID == screenAppID {
					a.procedures[ProcedureLockSnapshot] = snapshotHandler("locked", r.screen.IsLocked)
				}
			}
		}
		// Only screens with a backlight, such as laptops', have a brightness to control. Off until an
		// owner or admin enables it, so it doesn't come on where they had turned the screen app off.
		if r.screen.HasBrightness() {
			apps = append(apps, &app{
				ID: brightnessAppID, Name: "Brightness", DefaultOff: true, procedures: map[string]appkit.Handler{
					ProcedureBrightnessProperty:  propertyHandler(r.brightness),
					ProcedureScreenBrightnessGet: r.brightnessGet,
					ProcedureScreenBrightnessSet: r.brightnessSet,
				},
			})
		}
	}
	for _, a := range apps {
		a.KeyExchange = ProcedureKeyExchange
	}
	return apps
}

// Register registers the apps with deskconnd on session, its local socket, and serves the
// enabled ones' procedures there, following deskconnd as they're enabled and disabled.
func (r *RemoteControl) Register(session *xconn.Session) error {
	r.mu.Lock()
	r.session = session
	r.regs = map[string]xconn.RegisterResponse{}
	r.mu.Unlock()

	if err := r.enc.Register(session, ProcedureKeyExchange); err != nil {
		return err
	}
	description := session.Register(ProcedureDescribe, r.enc.Encrypted(r.describe)).Invoke(protocol.InvokeLast)
	if resp := description.Send(); resp.Err != nil {
		return resp.Err
	}
	if resp := session.Subscribe(appkit.TopicCapabilitiesChanged, r.handleCapabilitiesChanged).Send(); resp.Err != nil {
		return resp.Err
	}
	payload, err := json.Marshal(r.apps())
	if err != nil {
		return err
	}
	if resp := session.Call(appkit.ProcedureAppRegister).Args(payload).Send(); resp.Err != nil {
		return resp.Err
	}
	keys, err := appkit.ClientKeyExchange(session, appkit.ProcedureKeyExchange)
	if err != nil {
		return err
	}
	list, err := appkit.EncryptedCall(session, appkit.ProcedureCapabilitiesList, nil, keys)
	if err != nil {
		return err
	}
	return r.subscribe(json.RawMessage(list))
}

func (r *RemoteControl) handleCapabilitiesChanged(event *xconn.Event) {
	if len(event.Args()) == 0 {
		return
	}
	if err := r.subscribe(event.Args()[0]); err != nil {
		log.WithError(err).Error("failed to follow enabled apps")
	}
}

// appState is an app as deskconnd's apps list has it.
type appState struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// subscribe registers the procedures of the apps that list, deskconnd's apps list, has
// enabled, and unsubscribes the rest.
func (r *RemoteControl) subscribe(list any) error {
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	var states []appState
	if err := json.Unmarshal(data, &states); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.apps() {
		enabled := slices.ContainsFunc(states, func(s appState) bool { return s.ID == a.ID && s.Enabled })
		if !enabled {
			if err := r.unsubscribe(a); err != nil {
				return err
			}
			continue
		}
		for uri, h := range a.procedures {
			if _, ok := r.regs[uri]; ok {
				continue
			}
			resp := r.session.Register(uri, r.enc.Encrypted(h)).Invoke(protocol.InvokeLast).Send()
			if resp.Err != nil {
				return resp.Err
			}
			r.regs[uri] = resp
			log.Printf("Registered procedure %s", uri)
		}
	}
	return nil
}

// unsubscribe unregisters a's procedures. r must be locked.
func (r *RemoteControl) unsubscribe(a *app) error {
	for uri := range a.procedures {
		reg, ok := r.regs[uri]
		if !ok {
			continue
		}
		if err := reg.Unregister(); err != nil {
			return err
		}
		delete(r.regs, uri)
		log.Printf("Unregistered procedure %s", uri)
	}
	return nil
}

// invalidArgument marks err as the caller's, returned as ErrInvalidArgument.
func invalidArgument(err error) error {
	return &xconn.Error{URI: appkit.ErrInvalidArgument, Args: []any{err.Error()}}
}

// decodeRequest unmarshals req into out, reporting a missing or malformed request as the
// caller's error.
func decodeRequest(req []byte, out any) error {
	if req == nil {
		return invalidArgument(errors.New("missing request"))
	}
	if err := json.Unmarshal(req, out); err != nil {
		return invalidArgument(err)
	}
	return nil
}

func (r *RemoteControl) brightnessGet(_ context.Context, _ []byte) (any, error) {
	return r.screen.GetBrightness()
}

// brightnessSet sets the brightness to a percentage, which may be a decimal such as Flutter's
// 50.0, and returns the percentage the screen got, so a slider shows what the screen can do.
func (r *RemoteControl) brightnessSet(_ context.Context, req []byte) (any, error) {
	var brightness float64
	if err := decodeRequest(req, &brightness); err != nil {
		return nil, err
	}
	percent := int(math.Round(min(max(brightness, 1), 100)))
	state, err := r.brightness.Set(percent)
	return state.Value, err
}

func (r *RemoteControl) screenLock(_ context.Context, _ []byte) (any, error) {
	return nil, r.screen.Lock()
}

func (r *RemoteControl) screenIsLocked(_ context.Context, _ []byte) (any, error) {
	return r.screen.IsLocked()
}

func (r *RemoteControl) wallpaperGet(_ context.Context, _ []byte) (any, error) {
	path, data, err := r.screen.Wallpaper()
	if err != nil {
		return nil, err
	}
	return imageResult{Mime: imageMimeTypeByExt(path), Data: data}, nil
}

func (r *RemoteControl) wallpaperChecksum(_ context.Context, _ []byte) (any, error) {
	_, data, err := r.screen.Wallpaper()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (r *RemoteControl) listPlayers(_ context.Context, _ []byte) (any, error) {
	return r.mpris.ListPlayers()
}

// playerAction runs all on every player, or one on the player the request names.
func (r *RemoteControl) playerAction(all func() error, one func(string) error) appkit.Handler {
	return func(_ context.Context, req []byte) (any, error) {
		if req == nil {
			return nil, all()
		}
		var player string
		if err := decodeRequest(req, &player); err != nil {
			return nil, err
		}
		return nil, one(player)
	}
}

func (r *RemoteControl) audioMute(_ context.Context, _ []byte) (any, error) {
	return nil, r.setMuted(true)
}

func (r *RemoteControl) audioUnmute(_ context.Context, _ []byte) (any, error) {
	return nil, r.setMuted(false)
}

func (r *RemoteControl) audioToggleMute(_ context.Context, _ []byte) (any, error) {
	state, err := r.muted.Update(func(muted bool) bool { return !muted })
	return state.Value, err
}

func (r *RemoteControl) setMuted(muted bool) error {
	_, err := r.muted.Set(muted)
	return err
}

func (r *RemoteControl) audioIsMuted(_ context.Context, _ []byte) (any, error) {
	return r.audio.IsMuted()
}

// imageResult is an image as the procedures return it; Data is base64 in JSON.
type imageResult struct {
	Mime string `json:"mime"`
	Data []byte `json:"data"`
}

func (r *RemoteControl) screenshot(_ context.Context, _ []byte) (any, error) {
	data, err := r.screen.Screenshot()
	if err != nil {
		log.WithError(err).Error("screenshot failed")
		return nil, err
	}
	return imageResult{Mime: http.DetectContentType(data), Data: data}, nil
}

func (r *RemoteControl) screenshotPermission(_ context.Context, _ []byte) (any, error) {
	_, err := CaptureScreenshot(r.screen.sessionBus)
	return nil, err
}

func propertyHandler[T comparable](property *provider.Property[T]) appkit.Handler {
	return func(_ context.Context, req []byte) (any, error) {
		if len(req) == 0 {
			return property.Read()
		}
		var edit struct {
			Epoch string `json:"epoch"`
			Base  uint64 `json:"base_revision"`
			Value *T     `json:"value"`
		}
		if err := decodeRequest(req, &edit); err != nil {
			return nil, err
		}
		if edit.Epoch == "" || edit.Base == 0 || edit.Value == nil {
			return nil, invalidArgument(errors.New("incomplete property edit"))
		}
		state, err := property.Write(edit.Epoch, edit.Base, *edit.Value)
		if errors.Is(err, provider.ErrWrite) && refused(err) {
			log.WithError(err).Warn("property change refused")
			return map[string]bool{"rejected": true}, nil
		}
		return state, err
	}
}

// refused reports whether the device answered that it didn't make a change. Without an
// answer, the change may still have been made.
func refused(err error) bool {
	var bus dbus.Error
	if errors.As(err, &bus) {
		return !slices.Contains([]string{
			"org.freedesktop.DBus.Error.NoReply",
			"org.freedesktop.DBus.Error.Timeout",
			"org.freedesktop.DBus.Error.TimedOut",
			"org.freedesktop.DBus.Error.Disconnected",
		}, bus.Name)
	}
	var audio proto.Error
	return errors.As(err, &audio) && audio != proto.ErrTimeout && audio != proto.ErrConnectionTerminated
}

// snapshotHandler returns a service's only property in one object, as the app runtime polls it.
func snapshotHandler(property string, read func() (bool, error)) appkit.Handler {
	return func(_ context.Context, _ []byte) (any, error) {
		value, err := read()
		if err != nil {
			return nil, err
		}
		return map[string]bool{property: value}, nil
	}
}

// methodHandler runs an action that takes no arguments.
func methodHandler(run func() error) appkit.Handler {
	return func(_ context.Context, _ []byte) (any, error) {
		return nil, run()
	}
}

// controlMedia runs an action on the player its argument names.
func (r *RemoteControl) controlMedia(method string) appkit.Handler {
	return func(ctx context.Context, req []byte) (any, error) {
		var args []string
		if err := decodeRequest(req, &args); err != nil {
			return nil, err
		}
		if len(args) != 1 {
			return nil, invalidArgument(errors.New("expected one argument"))
		}
		return nil, r.mpris.control(ctx, args[0], method)
	}
}

const typeBoolean = "boolean"

// property is the type of a service's value.
type property struct {
	Type     string `json:"type"`
	Min      *int   `json:"min,omitempty"`
	Max      *int   `json:"max,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Writable bool   `json:"writable,omitempty"`
}

// method lists the types of an action's arguments.
type method struct {
	Args []string `json:"args,omitempty"`
}

// description is a service as an app's screens see it.
type description struct {
	ID         string              `json:"id"`
	Properties map[string]property `json:"properties,omitempty"`
	Methods    map[string]method   `json:"methods,omitempty"`
}

// service is one entry of the catalog the app runtime reads.
type service struct {
	Capability  string            `json:"capability"`
	Description description       `json:"service"`
	Routes      map[string]string `json:"routes,omitempty"`
	Snapshot    string            `json:"snapshot,omitempty"`
	Methods     map[string]string `json:"methods,omitempty"`
}

// describe advertises registered controls without reading devices or granting access.
func (r *RemoteControl) describe(_ context.Context, _ []byte) (any, error) {
	percent := func(name string) map[string]property {
		lowest, highest := 0, 100
		return map[string]property{
			name: {Type: "integer", Min: &lowest, Max: &highest, Unit: "%", Writable: true},
		}
	}
	flag := func(name string) map[string]property {
		return map[string]property{name: {Type: typeBoolean}}
	}
	media := map[string]property{}
	for _, name := range []string{"available", "playing", "has_art", "can_play_pause", "can_next", "can_previous"} {
		media[name] = property{Type: typeBoolean}
	}
	for _, name := range []string{"id", "player", "title", "artist", "album", "art"} {
		media[name] = property{Type: "string"}
	}
	byID := method{Args: []string{"string"}}
	catalog := []struct {
		procedure string
		service   service
	}{
		{ProcedureVolumeProperty, service{
			Capability:  "audio-volume",
			Description: description{ID: "io.meshine.audio/1", Properties: percent("volume")},
			Routes:      map[string]string{"volume": ProcedureVolumeProperty},
		}},
		{ProcedureMuteProperty, service{
			Capability: "audio",
			Description: description{
				ID:         "io.meshine.mute/1",
				Properties: map[string]property{"muted": {Type: typeBoolean, Writable: true}},
				Methods:    map[string]method{"mute": {}, "unmute": {}},
			},
			Routes:  map[string]string{"muted": ProcedureMuteProperty},
			Methods: map[string]string{"mute": ProcedureMuteMethod, "unmute": ProcedureUnmuteMethod},
		}},
		{ProcedureLockMethod, service{
			Capability:  screenAppID,
			Description: description{ID: "io.meshine.lock/1", Methods: map[string]method{"lock": {}}},
			Methods:     map[string]string{"lock": ProcedureLockMethod},
		}},
		{ProcedureLockSnapshot, service{
			Capability:  screenAppID,
			Description: description{ID: "io.meshine.lock-status/1", Properties: flag("locked")},
			Snapshot:    ProcedureLockSnapshot,
		}},
		{ProcedureMediaSnapshot, service{
			Capability: mediaPlayerAppID,
			Description: description{
				ID: "io.meshine.media/1", Properties: media,
				Methods: map[string]method{"play_pause": byID, "next": byID, "previous": byID},
			},
			Snapshot: ProcedureMediaSnapshot,
			Methods: map[string]string{
				"play_pause": ProcedureMediaPlayPause, "next": ProcedureMediaNext, "previous": ProcedureMediaPrevious,
			},
		}},
		{ProcedureBrightnessProperty, service{
			Capability:  brightnessAppID,
			Description: description{ID: "io.meshine.display/1", Properties: percent("brightness")},
			Routes:      map[string]string{"brightness": ProcedureBrightnessProperty},
		}},
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	services := make([]service, 0, len(catalog))
	for _, entry := range catalog {
		if _, enabled := r.regs[entry.procedure]; enabled {
			services = append(services, entry.service)
		}
	}
	return services, nil
}
