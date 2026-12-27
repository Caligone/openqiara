package hlsserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/caligone/openqiara/internal/aacenc"
	"github.com/caligone/openqiara/internal/hksv"
)

const (
	// LivePath is one endless MP4, for the web page: browsers other than
	// Safari do not play HLS, but take MP4 as it comes (Media Source
	// Extensions), a second behind the camera where HLS is four.
	LivePath = "/stream/live.mp4"
	// maxLive bounds the viewers, each with its own muxer and AAC encoder:
	// the camera has 128 MB of RAM.
	maxLive = 4
	// liveWrite is how long a viewer may take nothing before it is let go.
	liveWrite = 10 * time.Second
)

// serveLive streams the camera until the viewer leaves.
func (s *Server) serveLive(w http.ResponseWriter, r *http.Request) {
	if s.live.Add(1) > maxLive {
		s.live.Add(-1)
		unavailable(w, "trop de spectateurs à la fois")
		return
	}
	defer s.live.Add(-1)

	// The server's own deadline is for reading a request: left there, it
	// would end this one.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})

	var aac *aacenc.Stream
	if s.audio {
		var err error
		if aac, err = aacenc.NewStream(aacenc.LC, audioRate, audioBitrate); err != nil {
			s.log.Warn("live: no AAC encoder, video only", "error", err)
			aac = nil
		} else {
			defer aac.Close()
		}
	}
	sub := s.hub.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	noImage := time.AfterFunc(s.readyWait, cancel)
	defer noImage.Stop()

	started := false
	err := hksv.Live(ctx, sub.Samples(), aac, func(mime string, data []byte) error {
		if !started {
			if !noImage.Stop() {
				return context.Canceled
			}
			started = true
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Cache-Control", "no-store")
			s.log.Info("live: viewer started", "audio", aac != nil)
		}
		_ = rc.SetWriteDeadline(time.Now().Add(liveWrite))
		if _, err := w.Write(data); err != nil {
			return err
		}
		return rc.Flush()
	})
	if !started {
		if r.Context().Err() == nil {
			unavailable(w, "aucune image (clapet fermé ?)")
		}
		return
	}
	if errors.Is(err, hksv.ErrDiscontinuity) {
		s.log.Info("live: stream restarted, viewer has to come back")
	}
	s.log.Info("live: viewer stopped")
}

func unavailable(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"` + msg + `"}`))
}
