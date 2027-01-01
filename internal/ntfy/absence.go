package ntfy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// absence is how the phones learn that the camera fell silent. Cut off from
// power or from the Internet, it cannot tell. So a message already waits at
// the server, to be sent `after` a while, and the camera puts it off every
// `putOff`: once it no longer can, the message goes out by itself.
type absence struct {
	check, putOff, after time.Duration
}

// watchAbsence keeps that message waiting where the alerts go, and takes it
// back from where they no longer go.
func (s *Sender) watchAbsence(ctx context.Context) {
	var (
		at       Server    // where it waits
		last     time.Time // when it was last put off
		next     time.Time // when to put it off again
		failing  bool      // already in the log
		sequence string    // its name there: once it goes by it, always the same
		refused  *refusedError
	)
	for {
		srv := s.server()
		if sequence == "" {
			sequence = s.camera()
		}
		if at.Topic != "" && srv != at {
			err := s.takeBack(ctx, at, sequence)
			if err == nil || errors.As(err, &refused) || time.Since(last) >= s.after { // it is no longer there
				at, next, failing = Server{}, time.Time{}, false
			}
		}
		if srv.Topic != "" && sequence != "" && (at == Server{} || at == srv) && time.Now().After(next) {
			err := s.announce(ctx, srv, sequence, at == Server{})
			if err == nil {
				if at == srv && time.Since(last) >= s.after { // the message went out
					s.Send(Message{Title: "La caméra redonne des nouvelles", Text: "Elle a retrouvé Internet.", Tag: "house", Priority: Quiet})
				}
				at, last, next = srv, time.Now(), time.Now().Add(s.putOff)
			} else if errors.As(err, &refused) {
				next = time.Now().Add(s.putOff)
			}
			if err != nil && !failing {
				s.log.Warn("ntfy: if the camera is cut off now, the phones may not be told", "server", srv.URL, "error", err)
			}
			failing = err != nil
		}
		select {
		case <-time.After(s.check):
		case <-ctx.Done():
			return
		}
	}
}

// announce leaves the message at srv, in place of the one that waits there.
func (s *Sender) announce(ctx context.Context, srv Server, sequence string, first bool) error {
	if first {
		// A server older than ntfy 2.16 cannot: it would keep them all, and
		// send them. It does not know how to take one back either.
		if err := s.takeBack(ctx, srv, sequence+"-try"); err != nil {
			return fmt.Errorf("taking a message back, as ntfy 2.16 can: %w", err)
		}
	}
	return s.publish(ctx, srv, publication{
		Title:    "Plus de nouvelles de la caméra",
		Message:  fmt.Sprintf("Rien depuis %d minutes : coupure de courant ou d'Internet, ou caméra débranchée.", int(s.after.Minutes())),
		Priority: High, Tags: []string{"electric_plug"},
		Delay: fmt.Sprintf("%ds", int(s.after.Seconds())), SequenceID: sequence,
	})
}

// takeBack removes the message of that sequence before it goes out.
func (s *Sender) takeBack(ctx context.Context, srv Server, sequence string) error {
	return s.do(ctx, srv, http.MethodDelete, "/"+srv.Topic+"/"+sequence, nil)
}
