// Package ntfy tells phones what happens at home, through an ntfy server:
// ntfy.sh or one's own (docs/ntfy.md).
package ntfy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caligone/openqiara/internal/cacert"
)

// DefaultURL is the public server, free and without an account.
const DefaultURL = "https://ntfy.sh"

// Server is where the messages go. Whoever knows the topic reads them.
type Server struct {
	URL   string
	Topic string // empty: the alerts are off
	Token string // for a server that asks for one
}

// Message is what a phone shows.
type Message struct {
	Title    string
	Text     string
	Tag      string // the emoji before the title, by its ntfy name
	Priority int
}

// Priorities, as ntfy counts them.
const (
	Quiet  = 2 // no sound
	Normal = 3
	High   = 4
	Urgent = 5
)

// maxWaiting bounds what waits for the Internet to come back.
const maxWaiting = 50

// Sender sends the messages one at a time, the most urgent first. Without
// Internet they wait, and tell when they are from: late rather than lost.
// Nothing waits for it, least of all the alarm.
type Sender struct {
	server func() Server
	camera func() string
	client *http.Client
	log    *slog.Logger

	mu      sync.Mutex
	waiting []*waiting
	wake    chan struct{}

	retry, retryMax time.Duration // between the tries of a message
	late            time.Duration // a message that waited longer tells when it is from
	absence
}

// waiting is a message to send: once, however many times it happened since.
type waiting struct {
	Message
	first, last time.Time
	times       int
}

// NewSender returns a sender to server, read before each message: new
// settings apply at once. camera tells this camera from the others of the
// topic, the same after a restart; empty as long as it is not known.
func NewSender(server func() Server, camera func() string, logger *slog.Logger) *Sender {
	client := cacert.NewHTTPClient(20 * time.Second)
	// A followed redirection would turn the message into a mere visit, and
	// its 200 into a message sent.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Sender{
		server: server, camera: camera, client: client, log: logger,
		wake:  make(chan struct{}, 1),
		retry: 5 * time.Second, retryMax: 30 * time.Second, late: time.Minute,
		absence: absence{check: time.Minute, putOff: 30 * time.Minute, after: 45 * time.Minute},
	}
}

// Send has the phones told. It never waits.
func (s *Sender) Send(m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if i := slices.IndexFunc(s.waiting, func(w *waiting) bool { return w.Message == m }); i >= 0 {
		s.waiting[i].last = now
		s.waiting[i].times++
	} else {
		if len(s.waiting) >= maxWaiting {
			least := slices.MinFunc(s.waiting, byPriority)
			s.waiting = slices.DeleteFunc(s.waiting, func(w *waiting) bool { return w == least })
		}
		s.waiting = append(s.waiting, &waiting{Message: m, first: now, last: now, times: 1})
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Test sends a message at once, for the user to see whether it arrives.
func (s *Sender) Test(ctx context.Context, m Message) error {
	return s.publish(ctx, s.server(), publication{Title: m.Title, Message: m.Text, Priority: m.Priority, Tags: []string{m.Tag}})
}

// Run sends what waits, until ctx is done.
func (s *Sender) Run(ctx context.Context) {
	go s.watchAbsence(ctx)
	pause := s.retry
	for {
		w, times, text := s.next()
		if w == nil {
			select {
			case <-s.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		srv := s.server()
		if srv.Topic == "" { // turned off meanwhile
			s.done(w, times)
			continue
		}
		err := s.publish(ctx, srv, publication{Title: w.Title, Message: text, Priority: w.Priority, Tags: []string{w.Tag}})
		var refused *refusedError
		switch {
		case err == nil:
			if pause != s.retry {
				s.log.Info("ntfy: back", "server", srv.URL)
			}
			pause = s.retry
			s.done(w, times)
			continue
		case errors.As(err, &refused):
			s.log.Error("ntfy: message refused", "server", srv.URL, "title", w.Title, "error", err)
			s.done(w, times)
			continue
		case pause == s.retry:
			s.log.Warn("ntfy: unreachable, the messages wait", "server", srv.URL, "error", err)
		}
		select {
		case <-time.After(pause):
			pause = min(2*pause, s.retryMax)
		case <-ctx.Done():
			return
		}
	}
}

func byPriority(a, b *waiting) int { return a.Priority - b.Priority }

// next is the message to send, how many times it happened and what to write.
func (s *Sender) next() (w *waiting, times int, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.waiting) == 0 {
		return nil, 0, ""
	}
	w = slices.MaxFunc(s.waiting, byPriority) // the first of them
	return w, w.times, w.Text + w.when(s.late)
}

// done tells that w was sent, for as many times as it had happened.
func (s *Sender) done(w *waiting, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.times > times { // once more while it was being sent
		w.first, w.times = w.last, w.times-times
		return
	}
	s.waiting = slices.DeleteFunc(s.waiting, func(o *waiting) bool { return o == w })
}

// when tells when a message that waited is from.
func (w *waiting) when(late time.Duration) string {
	if time.Since(w.first) < late {
		return ""
	}
	// Counted back from now: the camera starts in 1970, until it gets the time.
	at := func(t time.Time) string { return time.Now().Add(-time.Since(t)).Format("15 h 04") }
	if w.times == 1 {
		return fmt.Sprintf(" C'était à %s.", at(w.first))
	}
	return fmt.Sprintf(" %d fois, de %s à %s.", w.times, at(w.first), at(w.last))
}

// publication is a message as ntfy takes it, in JSON at its root.
type publication struct {
	Topic    string   `json:"topic"`
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags,omitempty"`
	// Delay has the server keep the message that long before it sends it, and
	// SequenceID has the next one of the same name take its place.
	Delay      string `json:"delay,omitempty"`
	SequenceID string `json:"sequence_id,omitempty"`
}

// refusedError is the answer of an ntfy server that another try would not
// change. Anyone else's answer may: a box cut off from the Internet sends its
// own page in place of the server's.
type refusedError struct{ reason string }

func (e *refusedError) Error() string { return e.reason }

func (s *Sender) publish(ctx context.Context, srv Server, p publication) error {
	p.Topic = srv.Topic
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.do(ctx, srv, http.MethodPost, "/", body)
}

func (s *Sender) do(ctx context.Context, srv Server, method, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(srv.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return &refusedError{err.Error()}
	}
	req.Header.Set("User-Agent", "openqiara")
	if srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+srv.Token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		var withURL *url.Error
		if errors.As(err, &withURL) { // it holds the topic, a secret, and goes to the log
			err = withURL.Err
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	var answer struct {
		ID    string `json:"id"`
		Code  int    `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &answer) // a web page leaves it empty
	if resp.StatusCode == http.StatusOK && answer.ID != "" {
		return nil
	}
	if to, err := resp.Location(); err == nil {
		return fmt.Errorf("%s to %s://%s", resp.Status, to.Scheme, to.Host)
	}
	if answer.Code == 0 {
		return fmt.Errorf("%s, but not from an ntfy server", resp.Status)
	}
	reason := fmt.Sprintf("%s: %s", resp.Status, answer.Error)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return errors.New(reason)
	}
	return &refusedError{reason}
}
