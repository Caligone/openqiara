package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/config"
)

// browse sends a request as a browser on the LAN would, through the same
// chain as Start.
func browse(t *testing.T, password, method, host, origin string) *httptest.ResponseRecorder {
	t.Helper()
	s, mux := newTestServerAndMux(t, nil)
	if password != "" {
		hash, err := config.HashAdminPassword(password)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.Update(func(c *config.Config) { c.Admin.PasswordHash = hash }); err != nil {
			t.Fatal(err)
		}
	}
	path, body := "/api/v1/status", ""
	if method == http.MethodPost {
		path, body = "/api/v1/commands/alarm", `{"action":"disarm"}`
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if password != "" {
		req.SetBasicAuth("admin", password)
	}
	rec := httptest.NewRecorder()
	s.handler(mux).ServeHTTP(rec, req)
	return rec
}

func TestOtherSitesCannotDriveTheCamera(t *testing.T) {
	const cam = "openqiara.local"
	for _, tc := range []struct {
		name, password, method, host, origin string
		refused                              bool
	}{
		{"the camera's page", "", "POST", cam, "http://" + cam, false},
		{"the camera's page by IP", "", "POST", "192.168.1.20", "http://192.168.1.20", false},
		{"curl, an app, a script", "", "POST", cam, "", false},
		{"another site", "", "POST", cam, "https://evil.example", true},
		{"a sandboxed frame", "", "POST", cam, "null", true},
		{"another site, password remembered", "secret", "POST", cam, "https://evil.example", true},
		{"a site's domain pointed at the camera", "", "POST", "evil.example", "http://evil.example", true},
		{"the same, reading", "", "GET", "evil.example", "", true},
		{"a reverse proxy, with a password", "secret", "POST", "cam.example.com", "https://cam.example.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := browse(t, tc.password, tc.method, tc.host, tc.origin)
			if refused := rec.Code == http.StatusForbidden; refused != tc.refused {
				t.Fatalf("status %d, want refused = %v: %s", rec.Code, tc.refused, rec.Body)
			}
			if !tc.refused && rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
		})
	}
}

// Without this header, a browser does not let another site read an answer.
func TestNoCORSHeader(t *testing.T) {
	rec := browse(t, "", "GET", "openqiara.local", "https://evil.example")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("Access-Control-Allow-Origin: %q", got)
	}
}

// The vendor daemons call the camera by their dead cloud's name.
func TestVendorDaemonsStillServed(t *testing.T) {
	s, mux := newTestServerAndMux(t, nil)
	req := httptest.NewRequest("GET", "/", nil)
	req.Host, req.RemoteAddr = "x.srv.home-labs.fr", "127.0.0.1:40000"
	rec := httptest.NewRecorder()
	s.handler(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestHomeName(t *testing.T) {
	for host, want := range map[string]bool{
		"openqiara.local": true, "OpenQiara.Local.": true, "openqiara.local:8080": true,
		"hlcam02": true, "hlcam02.lan": true, "hlcam02.home": true, "": true,
		"192.168.1.20:80": true, "[fe80::1]": true, "[2001:db8::1]:80": true,
		"evil.example": false, "local.evil.example": false, "evil.box": false,
		"192.168.1.20.evil.example": false, "evillocal.com": false,
	} {
		if got := homeName(host); got != want {
			t.Errorf("homeName(%q) = %v", host, got)
		}
	}
}

// TestSatelliteGuarded: a satellite's video is kept from other sites as the
// hub's is.
func TestSatelliteGuarded(t *testing.T) {
	s, _ := newTestServerAndMux(t, nil)
	h := Guard(s.store, s.log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	for host, want := range map[string]int{"192.168.1.30": 200, "evil.example": 403} {
		req := httptest.NewRequest("GET", "/stream/index.m3u8", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", host, rec.Code, want)
		}
	}
}
