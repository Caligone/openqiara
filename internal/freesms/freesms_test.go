package freesms

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
)

var ctx = context.Background()

// fakeFree answers the given statuses in turn, then 200, and hands over the
// requests. The real one reads the URL, in percent-encoded UTF-8: it loses
// the accents of a JSON POST, and does not read a form.
func fakeFree(t *testing.T, statuses ...int) (string, chan url.Values) {
	got := make(chan url.Values, 50)
	answers := make(chan int, len(statuses))
	for _, s := range statuses {
		answers <- s
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || q.Get("user") == "" || q.Get("pass") == "" || q.Get("msg") == "" || strings.Contains(r.URL.RawQuery, "+") {
			t.Errorf("not what Free reads: %s %s", r.Method, r.URL)
		}
		got <- q
		select {
		case s := <-answers:
			w.WriteHeader(s)
		default:
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func newSender(t *testing.T, cfg config.SMSConfig, url string) *Sender {
	cfg.Enabled, cfg.User, cfg.Pass = true, "12345678", "s3cret&key"
	s := New(cfg, Hooks{
		Sensors:     func() []camera.Sensor { return []camera.Sensor{{ID: 7, Type: "DWS", Label: "Porte d'entrée"}} },
		TriggeredBy: func() int { return 7 },
	}, x509.NewCertPool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.url, s.retryMin, s.retryMax = url, 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func next(t *testing.T, got chan url.Values) string {
	t.Helper()
	select {
	case v := <-got:
		if v.Get("user") != "12345678" || v.Get("pass") != "s3cret&key" {
			t.Errorf("credentials: %v", v)
		}
		return v.Get("msg")
	case <-time.After(5 * time.Second):
		t.Fatal("no SMS")
		return ""
	}
}

func none(t *testing.T, got chan url.Values) {
	t.Helper()
	select {
	case v := <-got:
		t.Fatalf("unexpected SMS: %q", v.Get("msg"))
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAnswers(t *testing.T) {
	for status, want := range map[int]error{200: nil, 400: ErrRequest, 402: ErrTooMany, 403: ErrRefused, 500: ErrServer, 302: ErrServer} {
		u, got := fakeFree(t, status)
		s := newSender(t, config.SMSConfig{}, u)
		if err := s.Test(ctx); !errors.Is(err, want) || (err == nil) != (s.Error() == "") {
			t.Errorf("%d: %v, status %q", status, err, s.Error())
		}
		next(t, got)
	}
	s := newSender(t, config.SMSConfig{}, "http://127.0.0.1:1")
	// The URL holds the key: no error may tell it, they are shown and logged.
	for _, bad := range []string{"http://127.0.0.1:1", "http://bad host", "nothing://x"} {
		s.url = bad
		if err := s.Test(ctx); err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "12345678") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	s.SetConfig(config.SMSConfig{User: "12345678"})
	if err := s.Test(ctx); !errors.Is(err, ErrMissing) {
		t.Errorf("no key: %v", err)
	}
}

func TestEncoding(t *testing.T) {
	u, got := fakeFree(t)
	s := newSender(t, config.SMSConfig{}, u)
	const text = "Porte d'entrée & garage + 50 % : ça a été forcé, être à côté"
	if err := s.Send(ctx, text); err != nil {
		t.Fatal(err)
	}
	if m := next(t, got); m != text {
		t.Errorf("got %q", m)
	}
}

func TestIntrusion(t *testing.T) {
	u, got := fakeFree(t)
	s := newSender(t, config.SMSConfig{}, u)
	_ = s.PublishAlarmState(ctx, "disarmed") // restored: no news
	_ = s.Start(ctx, nil, nil)
	s.PersonSeen()                             // someone home
	_ = s.PublishAlarmState(ctx, "armed_away") // only with events "all"
	none(t, got)
	s.PersonSeen()
	s.PersonSeen()
	if m := next(t, got); !strings.Contains(m, "personne détectée") {
		t.Errorf("person: %q", m)
	}
	for _, state := range []string{"pending", "triggered", "triggered", "disarmed"} {
		_ = s.PublishAlarmState(ctx, state)
	}
	for _, want := range []string{"intrusion possible par Porte d'entrée à ", "ALARME DÉCLENCHÉE par Porte d'entrée à ", "alarme désarmée à "} {
		if m := next(t, got); !strings.HasPrefix(m, "OpenQiara : "+want) {
			t.Errorf("got %q, want %q", m, want)
		}
	}
	none(t, got)
}

func TestAllEvents(t *testing.T) {
	u, got := fakeFree(t)
	s := newSender(t, config.SMSConfig{Events: "all"}, u)
	_ = s.PublishAlarmState(ctx, "disarmed")
	_ = s.Start(ctx, nil, nil)
	if m := next(t, got); !strings.Contains(m, "démarré") {
		t.Errorf("start: %q", m)
	}
	s.PersonSeen() // someone home
	_ = s.PublishAlarmState(ctx, "armed_away")
	s.PersonSeen()
	s.PersonSeen()
	for _, want := range []string{"armée (absence)", "personne détectée"} {
		if m := next(t, got); !strings.Contains(m, want) {
			t.Errorf("got %q, want %q", m, want)
		}
	}
	none(t, got)
}

func TestSensors(t *testing.T) {
	u, got := fakeFree(t)
	s := newSender(t, config.SMSConfig{}, u)
	siren := camera.Sensor{ID: 8, Type: "SRN", Reachable: true, Battery: 50}
	_ = s.Start(ctx, []camera.Sensor{siren}, nil)
	low := true
	siren.Battery, siren.BatteryLow = 3, &low
	_ = s.PublishSensorState(ctx, siren)
	_ = s.PublishSensorState(ctx, siren)
	if m := next(t, got); !strings.Contains(m, "Sirène 8, batterie faible (3 %)") {
		t.Errorf("battery: %q", m)
	}
	siren.Reachable = false
	_ = s.PublishSensorState(ctx, siren)
	if m := next(t, got); !strings.Contains(m, "Sirène 8 ne répond plus") {
		t.Errorf("silent: %q", m)
	}
	none(t, got)
}

func TestRetry(t *testing.T) {
	u, got := fakeFree(t, 402, 500)
	s := newSender(t, config.SMSConfig{}, u)
	_ = s.Start(ctx, nil, nil)
	_ = s.PublishAlarmState(ctx, "triggered")
	for range 3 {
		if m := next(t, got); !strings.Contains(m, "DÉCLENCHÉE") {
			t.Errorf("got %q", m)
		}
	}
	none(t, got)
	if e := s.Error(); e != "" {
		t.Errorf("error left: %s", e)
	}
}

// Trying again with a wrong key would not help.
func TestRefusedNotRetried(t *testing.T) {
	u, got := fakeFree(t, 403)
	s := newSender(t, config.SMSConfig{}, u)
	_ = s.Start(ctx, nil, nil)
	_ = s.PublishAlarmState(ctx, "triggered")
	next(t, got)
	none(t, got)
	if !strings.Contains(s.Error(), "Espace Abonné") {
		t.Errorf("error %q", s.Error())
	}
}

// An alarm does not wait behind a battery message Free holds back.
func TestAlarmGoesFirst(t *testing.T) {
	u, got := fakeFree(t, 402)
	s := newSender(t, config.SMSConfig{}, u)
	s.retryMin, s.retryMax = time.Hour, time.Hour
	siren := camera.Sensor{ID: 8, Type: "SRN", Reachable: true}
	_ = s.Start(ctx, []camera.Sensor{siren}, nil)
	siren.Reachable = false
	_ = s.PublishSensorState(ctx, siren)
	next(t, got)
	time.Sleep(20 * time.Millisecond) // now waiting for its second try
	_ = s.PublishAlarmState(ctx, "triggered")
	if m := next(t, got); !strings.Contains(m, "DÉCLENCHÉE") {
		t.Errorf("got %q", m)
	}
	none(t, got)
}

// The alarm engine publishes under its lock.
func TestPublishNeverBlocks(t *testing.T) {
	s := newSender(t, config.SMSConfig{Events: "all"}, "http://127.0.0.1:1") // never started
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 5 * queueSize {
			_ = s.PublishAlarmState(ctx, []string{"disarmed", "armed_away"}[i%2])
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked")
	}
}

func TestDisabled(t *testing.T) {
	u, got := fakeFree(t)
	s := newSender(t, config.SMSConfig{}, u)
	s.SetConfig(config.SMSConfig{User: "12345678", Pass: "x"})
	_ = s.Start(ctx, nil, nil)
	_ = s.PublishAlarmState(ctx, "triggered")
	none(t, got)
}
