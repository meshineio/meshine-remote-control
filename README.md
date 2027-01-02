# remotecontrol-app

Remote control for a [Deskconn](https://github.com/xconnio/deskconn) machine: screen brightness, lock and
wallpaper, screenshots, media players (MPRIS), audio mute and printing.

It runs next to `deskconnd` on the machine and registers its procedures on deskconnd's local socket
(`~/.deskconn/deskconn.sock`). If deskconnd isn't up yet, or restarts, the app keeps retrying the connection.

Calls are end-to-end encrypted, by this app itself. It serves its own key exchange,
`com.deskconn.remotecontrol.key.exchange`, the same X25519 exchange as deskconnd's `key.exchange`
but with separate keys: a client exchanges keys with it before calling the procedures below, and encrypts with
those keys, not deskconnd's.

On a desktop (`DISPLAY` or `WAYLAND_DISPLAY` set) everything is served; on a headless server only printing is.
Brightness is served only where the screen has a backlight (`/sys/class/backlight`), such as a laptop's, as
its own app, `brightness`, which is off until an owner or admin enables it.

## Procedures

| Procedure                                      | Needs a desktop |
|------------------------------------------------|-----------------|
| `com.deskconn.remotecontrol.screen.brightness.get` | yes             |
| `com.deskconn.remotecontrol.screen.brightness.set` | yes             |
| `com.deskconn.remotecontrol.screen.lock`           | yes             |
| `com.deskconn.remotecontrol.screen.islocked`       | yes             |
| `com.deskconn.remotecontrol.wallpaper.get`         | yes             |
| `com.deskconn.remotecontrol.wallpaper.checksum`    | yes             |
| `com.deskconn.remotecontrol.screenshot`            | yes             |
| `com.deskconn.remotecontrol.screenshot.permission` | yes             |
| `com.deskconn.remotecontrol.mpris.*`               | yes             |
| `com.deskconn.remotecontrol.audio.*`               | yes             |
| `com.deskconn.remotecontrol.printer.list`          | no              |
| `com.deskconn.remotecontrol.printer.print`         | no              |

Screenshots and printing are off until enabled in `~/.deskconn/config.yml` (`screenshot.enabled`,
`printing.mode`).

## Build and run

```bash
make build      # bin/remotecontrol-app
make run
```

## Revisioned properties

The desktop exposes two encrypted procedures for integer controls.

| Procedure | App | Range |
| --- | --- | --- |
| `com.deskconn.remotecontrol.audio.volume.property` | `audio-volume` | 0–100% |
| `com.deskconn.remotecontrol.screen.brightness.property` | `brightness` | 0–100% |

Audio Volume is a separate app, independent of mute access. Like mute, it's
on unless the owner or an admin turns it off. Volume is
the loudest channel on the default output, capped at normal volume. Scaling
preserves channel ratios when the peak is nonzero. Brightness uses the
existing backlight policy, which clamps requests below 1% to 1%.

Read with an empty payload. Poll to observe external changes. A reply
contains the current value, revision and an opaque property lifetime ID.

```json
{"value":35,"revision":1,"epoch":"example"}
```

To edit, send the last observed epoch and revision with the desired value.

```json
{"value":60,"base_revision":1,"epoch":"example"}
```

The provider refreshes the device before applying an edit. If the epoch
or revision differs, the reply includes `"conflict":true` and the current
state. The provider skips the write. Successful writes return the device
readback and advance the revision even when rounding leaves the value
unchanged. Other desktop software can still change the device between
a read and a write. Changes that revert between polls can go undetected.

A runtime host keeps the epoch outside YAML. On an epoch change, disconnect
the binding before observing the new state. For a same-epoch conflict,
observe the returned state and fail the pending write. Never replay an edit
automatically. After an uncertain write outcome, read again before editing.

## Service discovery

After the same key exchange, call `com.deskconn.remotecontrol.runtime.describe`
with an empty payload. Each entry lists a capability ID, a versioned service
description and the encrypted procedures that read, change or run its members.
Only services of enabled apps are listed. Discovery reads no device state.
Clients must still approve the provider and capability for the requesting
app and recheck permission before each operation.

## Use the services in an app

An app requires the capability and names the service it uses.

```yaml
requires: [audio-volume]
uses:
  device: io.meshine.audio/1
```

Its screens can then edit `device.volume` with a slider. A switch edits `muted`.

| Requires | Uses | Values | Actions |
| --- | --- | --- | --- |
| `audio-volume` | `io.meshine.audio/1` | `volume`, writable | |
| `brightness` | `io.meshine.display/1` | `brightness`, writable | |
| `audio` | `io.meshine.mute/1` | `muted`, writable | `mute()`, `unmute()` |
| `screen` | `io.meshine.lock/1` | | `lock()` |
| `screen` | `io.meshine.lock-status/1` | `locked` | |
| `media-player` | `io.meshine.media/1` | See below | `play_pause(id)`, `next(id)`, `previous(id)` |

Lock status is listed only where the desktop can report it. Xfce can't.

A button runs an action. This one uses `io.meshine.mute/1` as `sound`.

```yaml
type: button
if: not sound.muted
id: mute
text: Mute
on: { click: sound.mute() }
```

The media service follows the player that is playing, or else a paused one. Pass
`id` to an action to control the player on screen. Its values are:

- `available`, whether there is a player. The others are empty or false without one.
- `id`, `playing`, `player`, `title`, `artist` and `album`.
- `has_art` and `art`, the cover as a small embedded image. It appears shortly after the title.
- `can_play_pause`, `can_next` and `can_previous`.

```yaml
requires: [media-player]
uses:
  media: io.meshine.media/1
```

```yaml
type: column
children:
  - { type: image, if: media.has_art, src: "{{ media.art }}", alt: "{{ media.album }}" }
  - { type: text, if: media.available, text: "{{ media.title }}" }
  - type: button
    if: media.playing
    id: pause
    text: Pause
    bind: { disabled: not media.can_play_pause }
    on: { click: media.play_pause(media.id) }
```

See the [widget gallery](https://github.com/meshineio/meshine-app-runtime/blob/main/examples/gallery/screens/home.yaml)
for the widgets a screen can show.
