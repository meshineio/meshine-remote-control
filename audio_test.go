package remotecontrol_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/jfreymuth/pulse/proto"
	"github.com/stretchr/testify/require"

	remotecontrol "github.com/xconnio/remotecontrol-app"
	"github.com/xconnio/remotecontrol-app/internal/provider"
)

const baseRevision = "base_revision"

// editOf starts an edit based on state.
func editOf[T comparable](state provider.State[T]) map[string]any {
	return map[string]any{"epoch": state.Epoch, baseRevision: state.Revision}
}

type mixer struct{ channels proto.ChannelVolumes }

func (*mixer) Close() {}

func (m *mixer) RawRequest(req proto.RequestArgs, reply proto.Reply) error {
	switch msg := req.(type) {
	case *proto.GetSinkInfo:
		info := reply.(*proto.GetSinkInfoReply)
		info.SinkIndex = 7
		info.ChannelVolumes = append(proto.ChannelVolumes{}, m.channels...)
	case *proto.SetSinkVolume:
		if msg.SinkIndex != 7 {
			return fmt.Errorf("wrong sink")
		}
		m.channels = msg.ChannelVolumes
	default:
		return fmt.Errorf("unexpected audio request")
	}
	return nil
}

func TestVolumeProperty(t *testing.T) {
	sessions := setupRouterAndConnectSessions(t, 2)
	device := &mixer{proto.ChannelVolumes{32768, 16384}}
	audio := remotecontrol.AudioForTest(device)
	r := remotecontrol.New(nil, nil, audio, true)
	require.NoError(t, r.Register(sessions[0]))
	request := func(req any) provider.State[int] {
		data, err := call(t, sessions[1], remotecontrol.ProcedureVolumeProperty, req)
		require.NoError(t, err)
		var state provider.State[int]
		require.NoError(t, json.Unmarshal(data, &state))
		return state
	}
	first := request(nil)
	require.Equal(t, 50, first.Value)
	edit := editOf(first)
	_, err := call(t, sessions[1], remotecontrol.ProcedureVolumeProperty, edit)
	require.Error(t, err)
	edit["value"] = 75
	next := request(edit)
	require.Equal(t, 75, next.Value)
	require.Equal(t, proto.ChannelVolumes{49152, 24576}, device.channels)
	edit["value"] = 0
	require.True(t, request(edit).Conflict)
	edit[baseRevision] = next.Revision
	require.Zero(t, request(edit).Value)
	require.Equal(t, proto.ChannelVolumes{0, 0}, device.channels)
	require.NoError(t, audio.SetVolume(100))
	require.Equal(t, proto.ChannelVolumes{65536, 65536}, device.channels)
	require.Error(t, audio.SetVolume(101))
}

// refusingMixer answers every volume change with err.
type refusingMixer struct {
	mixer
	err error
}

func (m *refusingMixer) RawRequest(req proto.RequestArgs, reply proto.Reply) error {
	if _, ok := req.(*proto.SetSinkVolume); ok {
		return m.err
	}
	return m.mixer.RawRequest(req, reply)
}

func TestRefusedVolumeChange(t *testing.T) {
	sessions := setupRouterAndConnectSessions(t, 2)
	device := &refusingMixer{mixer: mixer{proto.ChannelVolumes{32768}}, err: proto.ErrAccessDenied}
	r := remotecontrol.New(nil, nil, remotecontrol.AudioForTest(device), true)
	require.NoError(t, r.Register(sessions[0]))
	data, err := call(t, sessions[1], remotecontrol.ProcedureVolumeProperty, nil)
	require.NoError(t, err)
	var state provider.State[int]
	require.NoError(t, json.Unmarshal(data, &state))

	edit := editOf(state)
	edit["value"] = 80
	data, err = call(t, sessions[1], remotecontrol.ProcedureVolumeProperty, edit)
	require.NoError(t, err)
	require.JSONEq(t, `{"rejected":true}`, string(data))

	// Without an answer, the change may have been made.
	device.err = proto.ErrTimeout
	_, err = call(t, sessions[1], remotecontrol.ProcedureVolumeProperty, edit)
	require.Error(t, err)
}

func TestRefused(t *testing.T) {
	require.True(t, remotecontrol.Refused(dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied"}))
	require.False(t, remotecontrol.Refused(dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}))
	require.False(t, remotecontrol.Refused(dbus.ErrClosed))
}

// mutingMixer also keeps whether the output is muted.
type mutingMixer struct {
	mixer
	muted bool
}

func (m *mutingMixer) RawRequest(req proto.RequestArgs, reply proto.Reply) error {
	if msg, ok := req.(*proto.SetSinkMute); ok {
		m.muted = msg.Mute
		return nil
	}
	if err := m.mixer.RawRequest(req, reply); err != nil {
		return err
	}
	if info, ok := reply.(*proto.GetSinkInfoReply); ok {
		info.Mute = m.muted
	}
	return nil
}

func TestMuteService(t *testing.T) {
	sessions := setupRouterAndConnectSessions(t, 2)
	device := &mutingMixer{mixer: mixer{proto.ChannelVolumes{32768}}}
	r := remotecontrol.New(nil, nil, remotecontrol.AudioForTest(device), true)
	require.NoError(t, r.Register(sessions[0]))
	for _, step := range []struct {
		method string
		muted  bool
	}{
		{remotecontrol.ProcedureMuteMethod, true},
		{remotecontrol.ProcedureMuteMethod, true},
		{remotecontrol.ProcedureUnmuteMethod, false},
	} {
		_, err := call(t, sessions[1], step.method, []any{})
		require.NoError(t, err)
		require.Equal(t, step.muted, device.muted)
	}

	request := func(req any) provider.State[bool] {
		data, err := call(t, sessions[1], remotecontrol.ProcedureMuteProperty, req)
		require.NoError(t, err)
		var state provider.State[bool]
		require.NoError(t, json.Unmarshal(data, &state))
		return state
	}
	first := request(nil)
	require.False(t, first.Value)
	edit := editOf(first)
	edit["value"] = true
	require.True(t, request(edit).Value)
	require.True(t, device.muted)
	edit["value"] = false
	require.True(t, request(edit).Conflict)
	require.True(t, device.muted)
	// Other ways to change it also make the earlier edit stale, even if the value ends up the same.
	_, err := call(t, sessions[1], remotecontrol.ProcedureUnmuteMethod, []any{})
	require.NoError(t, err)
	edit[baseRevision] = request(nil).Revision
	for range 2 {
		_, err = call(t, sessions[1], remotecontrol.ProcedureAudioToggleMute, nil)
		require.NoError(t, err)
	}
	edit["value"] = true
	require.True(t, request(edit).Conflict)
	require.False(t, device.muted)
}
