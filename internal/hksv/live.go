package hksv

import (
	"context"
	"errors"
	"fmt"

	"github.com/caligone/openqiara/internal/aacenc"
	"github.com/caligone/openqiara/internal/camera"
)

// ErrDiscontinuity ends a live stream whose clock jumped, the camera's
// video having restarted, or whose sound drifted from the picture: a player
// has to start afresh.
var ErrDiscontinuity = errors.New("hksv: discontinuity in the stream")

const (
	// liveFragmentMs: a fragment per IDR (one every 0.5 s), the least delay.
	liveFragmentMs = 500
	// liveJump and liveDrift are what a player gets over by itself, 90 kHz.
	liveJump  = 5 * videoClock
	liveDrift = videoClock
)

// Live muxes samples, a hub's, into the same fMP4 as a recording but for as
// long as they come, for a browser to play as it arrives: emit gets the init
// segment, then a fragment per IDR. mime is the content type with its
// codecs. aac (nil: no sound) encodes the microphone.
func Live(ctx context.Context, samples <-chan camera.Sample, aac *aacenc.Stream, emit func(mime string, data []byte) error) error {
	m := newMuxer(liveFragmentMs, aac)
	last := int64(-1)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case s, ok := <-samples:
			if !ok {
				return nil
			}
			if s.IsVideo {
				if last >= 0 && (s.PTS < last || s.PTS-last > liveJump) {
					return ErrDiscontinuity
				}
				last = s.PTS
			}
			out, err := m.write(s)
			if err != nil {
				return err
			}
			if len(out) == 0 {
				continue
			}
			for _, b := range out {
				if err := emit(m.mime(), b); err != nil {
					return err
				}
			}
			// The sound counts frames: samples lost, or a microphone's clock
			// off the video's, add up over the hours.
			if m.audioPos >= 0 {
				if d := m.audioPos*videoClock/audioRate - (last - m.start); d > liveDrift || d < -liveDrift {
					return ErrDiscontinuity
				}
			}
		}
	}
}

// mime is the stream's content type, once the init segment went out.
func (m *muxer) mime() string {
	codecs := "avc1"
	if len(m.sps) > 3 {
		codecs = fmt.Sprintf("avc1.%02x%02x%02x", m.sps[1], m.sps[2], m.sps[3])
	}
	if m.withAudio {
		codecs += ", mp4a.40.2"
	}
	return `video/mp4; codecs="` + codecs + `"`
}
