package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/homenet"
)

// httptest's requests come from 192.0.2.1: at home, for these tests.
func init() {
	atHome = func(remote string) bool {
		return strings.HasPrefix(remote, "192.0.2.") || homenet.Contains(remote)
	}
}

func TestOutsideTheHome(t *testing.T) {
	const home, outside = "192.168.1.20:5000", "203.0.113.5:5000"
	hash, err := config.HashAdminPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, from, path      string
		password, remoteVideo bool
		want                  int
	}{
		{"page at home", home, "/api/v1/status", false, false, 200},
		{"video at home", home, "/stream/x.m3u8", false, false, 200},
		{"page from outside, no password", outside, "/api/v1/status", false, false, 403},
		{"video from outside, no password", outside, "/stream/x.m3u8", false, true, 403},
		{"page from outside, password", outside, "/api/v1/status", true, false, 200},
		{"video from outside, password", outside, "/stream/x.m3u8", true, false, 403},
		{"video from outside, allowed", outside, "/stream/x.m3u8", true, true, 200},
		{"starting the video from outside", outside, "/api/v1/commands/stream/start", true, false, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, mux := newTestServerAndMux(t, nil)
			s.SetHLS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
			if err := s.store.Update(func(c *config.Config) {
				c.RemoteVideo = tc.remoteVideo
				if tc.password {
					c.Admin.PasswordHash = hash
				}
			}); err != nil {
				t.Fatal(err)
			}
			method := "GET"
			if strings.Contains(tc.path, "/commands/") {
				method = "POST"
			}
			req := httptest.NewRequest(method, tc.path, nil)
			req.Host, req.RemoteAddr = "192.168.1.30", tc.from
			req.Header.Set("X-Forwarded-For", "192.168.1.20") // anybody can write it
			req.SetBasicAuth("admin", "secret")
			rec := httptest.NewRecorder()
			s.handler(mux).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("%d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestNotInAFrame(t *testing.T) {
	s, mux := newTestServerAndMux(t, nil)
	csp := func() string {
		rec := httptest.NewRecorder()
		s.handler(mux).ServeHTTP(rec, httptest.NewRequest("GET", "http://openqiara.local/", nil))
		return rec.Header().Get("Content-Security-Policy")
	}
	if got := csp(); got != "frame-ancestors 'self'" {
		t.Errorf("policy %q", got)
	}
	if err := s.store.Update(func(c *config.Config) { c.Web.AllowFraming = true }); err != nil {
		t.Fatal(err)
	}
	if got := csp(); got != "" {
		t.Errorf("allowed, policy %q", got)
	}
	// The page's own switch leaves the file's setting alone.
	req := httptest.NewRequest("PUT", "http://openqiara.local/api/v1/config/web", strings.NewReader(`{"enabled":true}`))
	s.handler(mux).ServeHTTP(httptest.NewRecorder(), req)
	if !s.store.Get().Web.AllowFraming {
		t.Error("allow_framing lost")
	}
}
