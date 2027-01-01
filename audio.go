package remotecontrol

import (
	"fmt"
	"slices"

	"github.com/jfreymuth/pulse"
	"github.com/jfreymuth/pulse/proto"
)

type pulseClient interface {
	RawRequest(proto.RequestArgs, proto.Reply) error
	Close()
}

type Audio struct {
	client pulseClient
}

func NewAudio() *Audio {
	client, err := pulse.NewClient()
	if err != nil {
		return &Audio{}
	}
	return &Audio{client: client}
}

func (a *Audio) Close() {
	if a.client != nil {
		a.client.Close()
	}
}

func (a *Audio) defaultSinkInfo() (*proto.GetSinkInfoReply, error) {
	if a == nil || a.client == nil {
		return nil, fmt.Errorf("audio unavailable")
	}
	var reply proto.GetSinkInfoReply
	if err := a.client.RawRequest(&proto.GetSinkInfo{SinkIndex: proto.Undefined}, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (a *Audio) setMute(mute bool) error {
	sink, err := a.defaultSinkInfo()
	if err != nil {
		return err
	}
	return a.client.RawRequest(&proto.SetSinkMute{SinkIndex: sink.SinkIndex, Mute: mute}, nil)
}

func (a *Audio) Mute() error {
	return a.setMute(true)
}

func (a *Audio) Unmute() error {
	return a.setMute(false)
}

func (a *Audio) ToggleMute() (bool, error) {
	sink, err := a.defaultSinkInfo()
	if err != nil {
		return false, err
	}

	muted := !sink.Mute
	if err := a.client.RawRequest(&proto.SetSinkMute{SinkIndex: sink.SinkIndex, Mute: muted}, nil); err != nil {
		return false, err
	}

	return muted, nil
}

func (a *Audio) IsMuted() (bool, error) {
	sink, err := a.defaultSinkInfo()
	if err != nil {
		return false, err
	}
	return sink.Mute, nil
}

// Volume reports the loudest channel as a percentage of normal volume.
func (a *Audio) Volume() (int, error) {
	sink, err := a.defaultSinkInfo()
	if err != nil {
		return 0, err
	}
	if len(sink.ChannelVolumes) == 0 {
		return 0, fmt.Errorf("audio output has no channels")
	}
	peak := min(slices.Max(sink.ChannelVolumes), uint32(proto.VolumeNorm))
	return int((peak*100 + uint32(proto.VolumeNorm)/2) / uint32(proto.VolumeNorm)), nil
}

// SetVolume scales channels together to preserve the current balance.
func (a *Audio) SetVolume(percent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("invalid volume percentage")
	}
	sink, err := a.defaultSinkInfo()
	if err != nil {
		return err
	}
	channels := sink.ChannelVolumes
	if len(channels) == 0 {
		return fmt.Errorf("audio output has no channels")
	}
	peak := uint64(slices.Max(channels))
	target := (uint64(percent)*uint64(proto.VolumeNorm) + 50) / 100
	for i, v := range channels {
		scaled := target
		if peak != 0 {
			scaled = (uint64(v)*target + peak/2) / peak
		}
		if scaled > uint64(proto.VolumeNorm) {
			return fmt.Errorf("invalid channel volume")
		}
		channels[i] = uint32(scaled)
	}
	return a.client.RawRequest(&proto.SetSinkVolume{SinkIndex: sink.SinkIndex, ChannelVolumes: channels}, nil)
}
