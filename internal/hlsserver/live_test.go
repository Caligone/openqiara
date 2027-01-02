package hlsserver

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/mediahub"
)

func liveServer(t *testing.T, source mediahub.Source) (*Server, *httptest.Server) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := New(mediahub.New("fake", source, nil, logger), true, logger)
	srv := httptest.NewUnstartedServer(s)
	srv.Config.ReadTimeout = 300 * time.Millisecond // as the web server: must not end the stream
	srv.Start()
	t.Cleanup(srv.Close)
	return s, srv
}

// box reads the next MP4 box's type.
func box(t *testing.T, r io.Reader) string {
	t.Helper()
	var h [8]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		t.Fatalf("stream ended: %v", err)
	}
	if _, err := io.CopyN(io.Discard, r, int64(binary.BigEndian.Uint32(h[:]))-8); err != nil {
		t.Fatal(err)
	}
	return string(h[4:])
}

func waitNoViewer(t *testing.T, s *Server) {
	t.Helper()
	for range 100 {
		if s.live.Load() == 0 && s.hub.LastSample().Before(time.Now().Add(-100*time.Millisecond)) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("still streaming with nobody watching")
}

func TestLive(t *testing.T) {
	t.Parallel()
	s, srv := liveServer(t, fakeCamera)
	start := time.Now()
	resp, err := http.Get(srv.URL + LivePath)
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || !strings.HasPrefix(ct, `video/mp4; codecs="avc1.424028`) {
		t.Fatalf("%d %q", resp.StatusCode, ct)
	}
	want := []string{"ftyp", "moov", "moof", "mdat", "moof", "mdat", "moof", "mdat"}
	for i, w := range want {
		if got := box(t, resp.Body); got != w {
			t.Fatalf("box %d: %q, want %q", i, got, w)
		}
	}
	// Three fragments of 0.5 s, as they are made.
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("late: %v", d)
	}
	_ = resp.Body.Close()
	waitNoViewer(t, s)
}

func TestLiveLimits(t *testing.T) {
	t.Parallel()
	s, srv := liveServer(t, fakeCamera)
	for range maxLive {
		resp, err := http.Get(srv.URL + LivePath)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status)
		}
	}
	resp, err := http.Get(srv.URL + LivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || s.live.Load() != maxLive {
		t.Errorf("%s with %d viewers", resp.Status, s.live.Load())
	}
}

// The shutter closed, nothing comes: say so.
func TestLiveNoImage(t *testing.T) {
	t.Parallel()
	s, srv := liveServer(t, func(ctx context.Context) (<-chan camera.Sample, error) {
		ch := make(chan camera.Sample)
		context.AfterFunc(ctx, func() { close(ch) })
		return ch, nil
	})
	s.readyWait = 200 * time.Millisecond
	resp, err := http.Get(srv.URL + LivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "aucune image") {
		t.Errorf("%s %s", resp.Status, b)
	}
}
