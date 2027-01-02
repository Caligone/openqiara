package hksv

import (
	"context"
	"errors"
	"testing"

	"github.com/caligone/openqiara/internal/camera"
)

// The camera's video restarted: its clock goes back.
func TestLiveDiscontinuity(t *testing.T) {
	ch := make(chan camera.Sample, 500)
	for _, from := range []int64{100, 0} {
		for f := from; f < from+40; f++ {
			for _, s := range frame(f) {
				ch <- s
			}
		}
	}
	n := 0
	err := Live(context.Background(), ch, nil, func(mime string, _ []byte) error {
		if mime != `video/mp4; codecs="avc1.424028"` {
			t.Errorf("mime %s", mime)
		}
		n++
		return nil
	})
	if !errors.Is(err, ErrDiscontinuity) || n < 2 {
		t.Errorf("%v after %d writes", err, n)
	}
}
