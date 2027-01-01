package ntfy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const topic = "a-topic-nobody-guesses"

// fakeNtfy answers as ntfy.sh does, seen on 2027-01-01: the message in JSON,
// one that waits replaced by the next of its sequence, and deleted by DELETE.
type fakeNtfy struct {
	*httptest.Server

	mu      sync.Mutex
	status  int    // answered instead, when not 0; cut: the connection is
	page    string // answered instead, when not empty: this is not ntfy
	older   bool   // before ntfy 2.16: no sequence, no DELETE
	sent    []publication
	waiting map[string]time.Time // sequence → when it goes out
	auth    []string
}

// cut has the connection end without an answer.
const cut = -1

func newFakeNtfy(t *testing.T) *fakeNtfy {
	t.Helper()
	f := &fakeNtfy{waiting: map[string]time.Time{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeNtfy) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	switch {
	case f.status == cut:
		panic(http.ErrAbortHandler)
	case f.page != "":
		if f.status != 0 {
			w.Header().Set("Location", "https://elsewhere"+r.URL.Path)
			w.WriteHeader(f.status)
		}
		fmt.Fprint(w, f.page)
		return
	case f.status != 0:
		w.WriteHeader(f.status)
		fmt.Fprintf(w, `{"code":%d01,"http":%[1]d,"error":"no"}`, f.status)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/":
		var p publication
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Topic != topic {
			http.Error(w, `{"error":"bad"}`, http.StatusBadRequest)
			return
		}
		if p.Delay == "" {
			f.sent = append(f.sent, p)
			break
		}
		delay, err := time.ParseDuration(p.Delay)
		if err != nil {
			http.Error(w, `{"error":"bad delay"}`, http.StatusBadRequest)
			return
		}
		f.waiting[p.SequenceID] = time.Now().Add(delay)
	case r.Method == http.MethodDelete && !f.older && strings.HasPrefix(r.URL.Path, "/"+topic+"/"):
		delete(f.waiting, strings.TrimPrefix(r.URL.Path, "/"+topic+"/"))
	default:
		http.Error(w, `{"code":40401,"http":404,"error":"page not found"}`, http.StatusNotFound)
		return
	}
	fmt.Fprint(w, `{"id":"Q0MvrTdfUt3F","event":"message"}`)
}

func (f *fakeNtfy) set(status int) { f.answer(status, "") }

func (f *fakeNtfy) answer(status int, page string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.page = status, page
}

func (f *fakeNtfy) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.sent {
		out = append(out, p.Title+": "+p.Message)
	}
	return out
}

func (f *fakeNtfy) absence() (at time.Time, waits bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, waits = f.waiting["cam"]
	return at, waits && len(f.waiting) == 1
}

func cam() string { return "cam" }

// newTestSender runs a sender, its delays cut down, to the server that server
// returns. Its logs never hold the topic.
func newTestSender(t *testing.T, server func() Server) *Sender {
	t.Helper()
	var logs syncBuffer
	s := NewSender(server, cam, slog.New(slog.NewTextHandler(&logs, nil)))
	s.retry, s.retryMax, s.late = 10*time.Millisecond, 20*time.Millisecond, 150*time.Millisecond
	s.absence = absence{check: 10 * time.Millisecond, putOff: 50 * time.Millisecond, after: 2 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx); close(stopped) }()
	t.Cleanup(func() {
		cancel()
		<-stopped
		if strings.Contains(logs.String(), topic) {
			t.Errorf("the topic, a secret, is in the logs:\n%s", logs.String())
		}
	})
	return s
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func TestSend(t *testing.T) {
	f := newFakeNtfy(t)
	s := newTestSender(t, func() Server { return Server{URL: f.URL + "/", Topic: topic, Token: "tk_secret"} })
	s.Send(Message{Title: "Porte", Text: "Vient de s'ouvrir.", Tag: "door", Priority: High})
	eventually(t, "the message arrives", func() bool { return len(f.texts()) == 1 })
	want := publication{Topic: topic, Title: "Porte", Message: "Vient de s'ouvrir.", Priority: 4, Tags: []string{"door"}}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.sent[0]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("sent %+v, want %+v", got, want)
	}
	if slices.Contains(f.auth, "") || f.auth[0] != "Bearer tk_secret" {
		t.Errorf("Authorization = %q", f.auth)
	}
}

// TestOutage: nothing is lost, the alarm goes first, and what comes late tells
// when it is from, once however many times it happened.
func TestOutage(t *testing.T) {
	for name, out := range map[string]struct {
		status int
		page   string
	}{
		"no connection":                {status: cut},
		"server down":                  {status: 503},
		"too many messages":            {status: 429},
		"the box answers in its place": {page: "<html>No Internet</html>"},
		"or sends elsewhere":           {status: 302, page: "<html>"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeNtfy(t)
			f.answer(out.status, out.page)
			s := newTestSender(t, func() Server { return Server{URL: f.URL, Topic: topic} })
			s.Send(Message{Title: "Porte", Text: "Ouverte.", Priority: High})
			for range 3 {
				s.Send(Message{Title: "Salon", Text: "Mouvement.", Priority: High})
			}
			s.Send(Message{Title: "ALARME", Text: "Oui.", Priority: Urgent})
			time.Sleep(200 * time.Millisecond)
			s.Send(Message{Title: "Cuisine", Text: "Mouvement.", Priority: High})
			if got := f.texts(); len(got) != 0 {
				t.Fatalf("sent during the outage: %q", got)
			}
			f.set(0)
			eventually(t, "all arrive", func() bool { return len(f.texts()) == 4 })
			got, hour := f.texts(), `\d\d h \d\d`
			for i, want := range []string{`^ALARME: Oui\. C'était à ` + hour + `\.$`, `^Porte: Ouverte\. C'était à ` + hour + `\.$`,
				`^Salon: Mouvement\. 3 fois, de ` + hour + ` à ` + hour + `\.$`, `^Cuisine: Mouvement\.$`} {
				if !regexp.MustCompile(want).MatchString(got[i]) {
					t.Errorf("message %d = %q, want %s", i, got[i], want)
				}
			}
		})
	}
}

// TestRefused: an answer that will not change does not hold the next messages.
func TestRefused(t *testing.T) {
	for name, status := range map[string]int{"wrong token": 401, "no right to the topic": 403} {
		t.Run(name, func(t *testing.T) {
			f := newFakeNtfy(t)
			f.set(status)
			s := newTestSender(t, func() Server { return Server{URL: f.URL, Topic: topic} })
			if err := s.Test(t.Context(), Message{Title: "Essai"}); err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Errorf("Test = %v, want the status %d", err, status)
			}
			s.Send(Message{Title: "A"})
			eventually(t, "the message is given up", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.waiting) == 0 })
			f.set(0)
			s.Send(Message{Title: "B"})
			eventually(t, "the next one arrives", func() bool { return slices.Equal(f.texts(), []string{"B: "}) })
		})
	}
}

// TestNotNtfy: the user who tries a wrong address reads why it does not work.
func TestNotNtfy(t *testing.T) {
	f := newFakeNtfy(t)
	s := newTestSender(t, func() Server { return Server{URL: f.URL, Topic: topic} })
	for want, status := range map[string]int{"200 OK, but not from an ntfy server": 0, "301 Moved Permanently to https://elsewhere": 301} {
		f.answer(status, "<html>")
		if err := s.Test(t.Context(), Message{Title: "Essai"}); err == nil || err.Error() != want {
			t.Errorf("Test = %v, want %s", err, want)
		}
	}
}

// TestOff: turned off while messages wait, they are not for later.
func TestOff(t *testing.T) {
	f := newFakeNtfy(t)
	f.set(503)
	var mu sync.Mutex
	srv := Server{URL: f.URL, Topic: topic}
	s := newTestSender(t, func() Server { mu.Lock(); defer mu.Unlock(); return srv })
	s.Send(Message{Title: "A"})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	srv = Server{}
	mu.Unlock()
	eventually(t, "the message is dropped", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.waiting) == 0 })
	f.set(0)
	time.Sleep(50 * time.Millisecond)
	if got := f.texts(); len(got) != 0 {
		t.Errorf("sent once off: %q", got)
	}
}

// TestTooMany: what waits is bounded, and the alarm stays.
func TestTooMany(t *testing.T) {
	s := NewSender(func() Server { return Server{} }, cam, slog.New(slog.DiscardHandler))
	s.Send(Message{Title: "ALARME", Priority: Urgent})
	for i := range 2 * maxWaiting {
		s.Send(Message{Title: fmt.Sprint(i), Priority: High})
	}
	if n := len(s.waiting); n != maxWaiting || s.waiting[0].Title != "ALARME" {
		t.Errorf("%d messages wait, the first is %q", n, s.waiting[0].Title)
	}
}

// TestAbsence: a message waits at the server as long as the camera puts it
// off, and is taken back when the alerts are turned off.
func TestAbsence(t *testing.T) {
	f := newFakeNtfy(t)
	var mu sync.Mutex
	srv := Server{URL: f.URL, Topic: topic}
	newTestSender(t, func() Server { mu.Lock(); defer mu.Unlock(); return srv })
	eventually(t, "a message waits", func() bool { _, ok := f.absence(); return ok })
	first, _ := f.absence()
	eventually(t, "it is put off", func() bool { at, ok := f.absence(); return ok && at.After(first) })
	mu.Lock()
	srv = Server{}
	mu.Unlock()
	eventually(t, "it is taken back", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.waiting) == 0 })
	if got := f.texts(); len(got) != 0 {
		t.Errorf("sent %q", got)
	}
}

// TestAbsenceOver: the outage outlasted the message, which went out. The phone
// is told that the camera is back.
func TestAbsenceOver(t *testing.T) {
	f := newFakeNtfy(t)
	tries := 0
	camera := func() string { // its Wi-Fi comes after it
		if tries++; tries < 5 {
			return ""
		}
		return cam()
	}
	s := NewSender(func() Server { return Server{URL: f.URL, Topic: topic} }, camera, slog.New(slog.DiscardHandler))
	s.retry, s.retryMax = 10*time.Millisecond, 20*time.Millisecond
	s.absence = absence{check: 10 * time.Millisecond, putOff: 20 * time.Millisecond, after: 200 * time.Millisecond}
	go s.Run(t.Context())
	eventually(t, "a message waits", func() bool { _, ok := f.absence(); return ok })
	f.set(503)
	time.Sleep(300 * time.Millisecond)
	f.set(0)
	eventually(t, "the phone is told", func() bool { return len(f.texts()) == 1 })
	if got := f.texts()[0]; got != "La caméra redonne des nouvelles: Elle a retrouvé Internet." {
		t.Errorf("sent %q", got)
	}
}

// TestAbsenceOlderServer: a server that cannot take a message back would send
// each of them. None is left there, until it is updated.
func TestAbsenceOlderServer(t *testing.T) {
	f := newFakeNtfy(t)
	f.older = true
	s := newTestSender(t, func() Server { return Server{URL: f.URL, Topic: topic} })
	s.Send(Message{Title: "A"})
	eventually(t, "the alerts still go", func() bool { return len(f.texts()) == 1 })
	time.Sleep(200 * time.Millisecond)
	if _, ok := f.absence(); ok {
		t.Error("a message waits at a server that cannot take it back")
	}
	f.mu.Lock()
	asked := len(f.auth)
	f.older = false
	f.mu.Unlock()
	if asked > 10 { // one message, then every 50 ms, not every 10
		t.Errorf("asked %d times in 200 ms", asked)
	}
	eventually(t, "a message waits once it can", func() bool { _, ok := f.absence(); return ok })
}

// TestAbsenceFollows: the message follows the alerts to another server at once,
// long before it is to be put off.
func TestAbsenceFollows(t *testing.T) {
	before, after := newFakeNtfy(t), newFakeNtfy(t)
	var mu sync.Mutex
	srv := Server{URL: before.URL, Topic: topic}
	s := NewSender(func() Server { mu.Lock(); defer mu.Unlock(); return srv }, cam, slog.New(slog.DiscardHandler))
	s.absence = absence{check: 10 * time.Millisecond, putOff: time.Hour, after: 2 * time.Hour}
	go s.Run(t.Context())
	eventually(t, "a message waits", func() bool { _, ok := before.absence(); return ok })
	mu.Lock()
	srv.URL = after.URL
	mu.Unlock()
	eventually(t, "it waits at the other server", func() bool { _, ok := after.absence(); return ok })
	if _, ok := before.absence(); ok {
		t.Error("it still waits at the first one too")
	}
}

// TestAbsenceMoves: another server is chosen because the first one is gone. It
// does not hold the next one for longer than its message waited.
func TestAbsenceMoves(t *testing.T) {
	gone, next := newFakeNtfy(t), newFakeNtfy(t)
	var mu sync.Mutex
	srv := Server{URL: gone.URL, Topic: topic}
	var logs syncBuffer
	s := NewSender(func() Server { mu.Lock(); defer mu.Unlock(); return srv }, cam, slog.New(slog.NewTextHandler(&logs, nil)))
	s.absence = absence{check: 10 * time.Millisecond, putOff: 50 * time.Millisecond, after: 300 * time.Millisecond}
	go s.Run(t.Context())
	eventually(t, "a message waits", func() bool { _, ok := gone.absence(); return ok })
	gone.set(cut)
	asked := func() int { gone.mu.Lock(); defer gone.mu.Unlock(); return len(gone.auth) }
	before := asked()
	eventually(t, "it tries again and again", func() bool { return asked() >= before+3 })
	mu.Lock()
	srv.URL = next.URL
	mu.Unlock()
	eventually(t, "a message waits at the next one", func() bool { _, ok := next.absence(); return ok })
	if got := next.texts(); len(got) != 0 {
		t.Errorf("sent %q", got)
	}
	if text := logs.String(); strings.Count(text, "may not be told") != 1 || strings.Contains(text, topic) {
		t.Errorf("the log should tell once, without the topic:\n%s", text)
	}
}
