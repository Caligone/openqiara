package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

func TestNtfyConfig(t *testing.T) {
	const topic = "openqiara-0123456789abcdef"
	saved := config.NtfyConfig{Events: "alarm", Server: "https://ntfy.example", Topic: topic, Token: "tk_1"}
	for name, tc := range map[string]struct {
		was  config.NtfyConfig
		body string
		code int
		want config.NtfyConfig
	}{
		"first time":                {body: `{"events":"alarm","topic":"` + topic + `"}`, code: 200, want: config.NtfyConfig{Events: "alarm", Topic: topic}},
		"no topic":                  {body: `{"events":"alarm"}`, code: 400},
		"topic anyone would guess":  {body: `{"events":"alarm","topic":"maison"}`, code: 400},
		"topic with a slash":        {body: `{"events":"alarm","topic":"openqiara/0123456789abcdef"}`, code: 400},
		"unknown events":            {was: saved, body: `{"events":"sometimes"}`, code: 400, want: saved},
		"what the sensors see too":  {was: saved, body: `{"events":"armed"}`, code: 200, want: config.NtfyConfig{Events: "armed", Server: saved.Server, Topic: topic, Token: "tk_1"}},
		"at any time":               {was: saved, body: `{"events":"all"}`, code: 200, want: config.NtfyConfig{Events: "all", Server: saved.Server, Topic: topic, Token: "tk_1"}},
		"sent back masked":          {was: saved, body: `{"events":"alarm","server":"https://ntfy.example","topic":"********","token":"********"}`, code: 200, want: saved},
		"off, the topic is kept":    {was: saved, body: `{"events":"none"}`, code: 200, want: config.NtfyConfig{Events: "none", Server: saved.Server, Topic: topic, Token: "tk_1"}},
		"topic taken away while on": {was: saved, body: `{"topic":""}`, code: 400, want: saved},
		"another server, old token": {was: saved, body: `{"server":"https://elsewhere.example","token":"********"}`, code: 400, want: saved},
		"another server, no token":  {was: saved, body: `{"server":"https://elsewhere.example","token":""}`, code: 200, want: config.NtfyConfig{Events: "alarm", Server: "https://elsewhere.example", Topic: topic}},
		"server with a path":        {was: saved, body: `{"server":"https://ntfy.example/alerts"}`, code: 400, want: saved},
		"server with a password":    {was: saved, body: `{"server":"https://me:pass@ntfy.example"}`, code: 400, want: saved},
		"not a web server":          {was: saved, body: `{"server":"ntfy.example"}`, code: 400, want: saved},
		"not JSON":                  {was: saved, body: `{"events":`, code: 400, want: saved},
	} {
		t.Run(name, func(t *testing.T) {
			h, store := mqttTestServer(t)
			if err := store.Update(func(c *config.Config) { c.Ntfy = tc.was }); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config/ntfy", strings.NewReader(tc.body)))
			if rec.Code != tc.code {
				t.Errorf("PUT = %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			if got := store.Get().Ntfy; got != tc.want {
				t.Errorf("saved %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestNtfyConfigHidesSecrets: neither the topic nor the token leaves the
// camera, wherever the settings are read.
func TestNtfyConfigHidesSecrets(t *testing.T) {
	h, store := mqttTestServer(t)
	if err := store.Update(func(c *config.Config) {
		c.Ntfy = config.NtfyConfig{Events: "alarm", Topic: "openqiara-0123456789abcdef", Token: "tk_1"}
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/config/ntfy", "/api/v1/config"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if body := rec.Body.String(); strings.Contains(body, "0123456789abcdef") || strings.Contains(body, "tk_1") || !strings.Contains(body, `"events":"alarm"`) || !strings.Contains(body, `"server":"https://ntfy.sh"`) {
			t.Errorf("GET %s = %s", path, body)
		}
	}
}

func TestNtfyTest(t *testing.T) {
	status, got := 200, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Topic, Title string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		got = m.Topic + " " + m.Title
		w.WriteHeader(status)
		if status != 200 {
			fmt.Fprintf(w, `{"code":%d01,"http":%[1]d,"error":"forbidden"}`, status)
			return
		}
		fmt.Fprint(w, `{"id":"x"}`)
	}))
	defer server.Close()
	cfg := config.NtfyConfig{Events: "alarm", Server: server.URL, Topic: "openqiara-0123456789abcdef"}
	s, mux := newTestServerAndMux(t, nil)
	post := func() (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/commands/ntfy/test", nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := post(); code != 503 {
		t.Errorf("without a sender: %d %s, want 503", code, body)
	}
	s.SetPhones(ntfy.NewSender(func() ntfy.Server { return ntfy.Server{URL: server.URL, Topic: cfg.Topic} }, func() string { return "cam" }, slog.New(slog.DiscardHandler)))
	if code, body := post(); code != 409 || got != "" {
		t.Errorf("alerts off: %d %s, want 409", code, body)
	}
	if err := s.store.Update(func(c *config.Config) { c.Ntfy = cfg }); err != nil {
		t.Fatal(err)
	}
	if code, body := post(); code != 200 || got != cfg.Topic+" Essai d'OpenQiara" {
		t.Errorf("test: %d %s, the server got %q", code, body, got)
	}
	status = 403
	if code, body := post(); code != 502 || !strings.Contains(body, "forbidden") {
		t.Errorf("refused: %d %s, want 502 and why", code, body)
	}
}
