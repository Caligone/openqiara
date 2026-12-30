package hksv

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// A streamId may be bytes, which == cannot compare.
func TestStreamIDOfBytes(t *testing.T) {
	stopped := make(chan struct{})
	open := func() (RecordFunc, int) {
		return func(ctx context.Context, _ func([]byte, bool) error) error {
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		}, 0
	}
	ds := NewDataStream(NewDataSend(open, quiet).Serve, quiet)
	defer ds.Close()
	c := dial(t, ds)
	c.send(map[string]any{"protocol": "dataSend", "request": "open", "id": int64(1)},
		map[string]any{"target": "controller", "type": "ipcamera.recording", "streamId": []byte{1}, "reason": "motion"})
	c.recv()
	c.send(map[string]any{"protocol": "dataSend", "event": "close"}, map[string]any{"streamId": []byte{1}})
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the recording was not stopped")
	}
}

func TestNestingIsBounded(t *testing.T) {
	nested := func(n int) []byte { // {"a": [[...[]]]}, n arrays
		return append(append([]byte{0xe1, 0x41, 'a'}, bytes.Repeat([]byte{0xd1}, n-1)...), 0xd0)
	}
	if _, _, err := decodeDict(nested(maxDepth - 1)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, _, err := decodeDict(nested(maxDepth)); !errors.Is(err, errDeep) {
		t.Errorf("past the limit: %v, want %v", err, errDeep)
	}
	// Side by side is not nested.
	flat := append([]byte{0xe1, 0x41, 'a', 0xdf}, bytes.Repeat([]byte{0xd0}, 100)...)
	if _, _, err := decodeDict(append(flat, 0x03)); err != nil {
		t.Errorf("side by side: %v", err)
	}
}

func TestFragmentLength(t *testing.T) {
	for ms, want := range map[int]int64{0: 4000, -1: 4000, 1000: 1000, 10_000: 10_000, 2_000_000_000: 4000} {
		if got := newMuxer(ms, nil).fragment * 1000 / videoClock; got != want {
			t.Errorf("newMuxer(%d): fragments of %d ms, want %d", ms, got, want)
		}
	}
}
