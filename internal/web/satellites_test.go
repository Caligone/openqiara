package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

var satelliteKey = satellite.Key{1, 2, 3}

// TestAnnounceSatellite: the satellite's key opens that route and no other,
// admin password or not.
func TestAnnounceSatellite(t *testing.T) {
	s, mux := newTestServerAndMux(t, []camera.Sensor{{ID: 30, Type: "CAM"}})
	if err := s.store.Update(func(c *config.Config) {
		c.Admin.PasswordHash = "$2a$hash"
		c.Sensors = []config.SensorEntry{{ID: 30, Type: "CAM", SatelliteKey: satelliteKey.String()}}
		c.HomeKit = config.HomeKitConfig{Enabled: true, Pin: "11122333", Camera: config.HomeKitCameraConfig{Enabled: true}}
	}); err != nil {
		t.Fatal(err)
	}
	s.SetSatelliteUpdate(func() (string, bool) { return "v2", true })
	h := s.handler(mux)
	const announce = `{"version":"v1"}`
	first := httptest.NewRequest("POST", satellite.AnnouncePath, strings.NewReader(announce))
	_, auth := satellite.NewExchange(satelliteKey, "", []byte(announce))
	first.Header.Set("Authorization", auth)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, first)
	challenge := rec.Header().Get(satellite.ChallengeHeader)
	if rec.Code != http.StatusUnauthorized || challenge == "" || strings.Contains(rec.Body.String(), "11122333") {
		t.Fatalf("first contact: %d %q %s", rec.Code, challenge, rec.Body)
	}
	exchange, signed := satellite.NewExchange(satelliteKey, challenge, []byte(announce))
	old := "Bearer " + satelliteKey.String() // up to v0.1.0-rc.42
	for _, tc := range []struct {
		method, path, auth string
		want               int
	}{
		{"GET", "/api/v1/sensors", signed, http.StatusUnauthorized},
		{"POST", satellite.AnnouncePath, signed, http.StatusOK},
		{"POST", satellite.AnnouncePath, signed, http.StatusUnauthorized}, // heard, and sent again
		{"POST", satellite.AnnouncePath, old, http.StatusOK},
		{"POST", satellite.AnnouncePath, "Bearer bad", http.StatusUnauthorized},
		{"POST", satellite.AnnouncePath, "", http.StatusUnauthorized},
		{"GET", "/api/v1/sensors", old, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(announce))
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s %q = %d, want %d", tc.method, tc.path, tc.auth, rec.Code, tc.want)
		}
		if tc.want != http.StatusOK {
			continue
		}
		if tc.auth == signed && !exchange.FromHub(rec.Header().Get(satellite.ProofHeader), rec.Body.Bytes()) {
			t.Error("the answer is not signed")
		}
		var got satellite.Settings
		want := satellite.Settings{Name: "Caméra 30", HomeKitEnabled: true, HomeKitPin: "11122333", AdminPasswordHash: "$2a$hash", Release: "v2", MayReboot: true}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got != want {
			t.Errorf("settings %+v %v, want %+v", got, err, want)
		}
	}
}

func TestSatelliteShutter(t *testing.T) {
	h := newTestServer(t, nil)
	for body, want := range map[string]int{
		`{"open":true,"sensor_id":30}`: http.StatusOK,
		`{"open":true,"sensor_id":23}`: http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/commands/shutter", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", body, rec.Code, want)
		}
	}
}

// TestSatelliteStream: the hub passes on a satellite's video, and only that.
func TestSatelliteStream(t *testing.T) {
	var asked []string
	sat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		asked = append(asked, r.Host+" "+r.URL.Path+" "+user+":"+pass)
		_, _ = w.Write([]byte("#EXTM3U"))
	}))
	host := strings.TrimPrefix(sat.URL, "http://")
	h := newTestServer(t, []camera.Sensor{{ID: 23, Type: "DWS"}, {ID: 30, Type: "CAM", Host: host}, {ID: 31, Type: "CAM", Main: true}, {ID: 32, Type: "CAM"}})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("admin", "secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for body, want := range map[string]struct {
		code int
		hls  string
	}{
		``:                 {200, "/stream/HLS_TEST.m3u8"},
		`{"sensor_id":31}`: {200, "/stream/HLS_TEST.m3u8"},
		`{"sensor_id":30}`: {200, "/stream/camera/30/HLS_TEST.m3u8"},
		`{"sensor_id":32}`: {409, ""}, // not heard yet
		`{"sensor_id":23}`: {404, ""},
		`{`:                {400, ""},
	} {
		rec := call("POST", "/api/v1/commands/stream/start", body)
		var got struct{ HLS string }
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != want.code || got.HLS != want.hls {
			t.Errorf("start %s: %d %q, want %+v", body, rec.Code, got.HLS, want)
		}
	}
	if rec := call("GET", "/stream/camera/30/HLS_TEST.m3u8", ""); rec.Code != 200 || rec.Body.String() != "#EXTM3U" {
		t.Errorf("playlist: %d %s", rec.Code, rec.Body)
	}
	// The password stays here.
	if want := host + " /stream/HLS_TEST.m3u8 :"; len(asked) != 1 || asked[0] != want {
		t.Errorf("the satellite was asked %q, want %q", asked, want)
	}
	for _, path := range []string{"/stream/camera/23/x.ts", "/stream/camera/32/x.ts", "/stream/camera/x/x.ts"} {
		if rec := call("GET", path, ""); rec.Code != 404 {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
	// Only its /stream/: no path leads elsewhere on it.
	call("GET", "/stream/camera/30/..%2Fapi%2Fv1%2Fstatus", "")
	for _, a := range asked {
		if !strings.Contains(a, " /stream/") {
			t.Errorf("the satellite was asked %q", a)
		}
	}
	sat.Close()
	if rec := call("GET", "/stream/camera/30/HLS_TEST.m3u8", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("satellite off: %d", rec.Code)
	}
}

// A visitor let in here sees the satellite's video, however they logged in:
// the satellite is given this camera's own cookie, never theirs.
func TestSatelliteStreamLogin(t *testing.T) {
	s := loginServer(t)
	key := satelliteKey
	hash := s.store.Get().Admin.PasswordHash
	log := slog.New(slog.DiscardHandler)

	satStore := config.NewStore(filepath.Join(t.TempDir(), "satellite.json"))
	satAdmin := func(hash string, k satellite.Key) {
		t.Helper()
		if err := satStore.Update(func(c *config.Config) {
			c.Admin = config.AdminConfig{PasswordHash: hash, SessionKey: k.SessionKey()}
		}); err != nil {
			t.Fatal(err)
		}
	}
	satAdmin(hash, key)
	var heard http.Header
	guarded := Guard(satStore, log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("#EXTM3U")) }))
	sat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard = r.Header.Clone()
		guarded.ServeHTTP(w, r)
	}))
	defer sat.Close()

	s.cam = &stubCamera{sensors: []camera.Sensor{{ID: 30, Type: "CAM", Host: strings.TrimPrefix(sat.URL, "http://")}}}
	if err := s.store.Update(func(c *config.Config) {
		c.Sensors = []config.SensorEntry{{ID: 30, Type: "CAM", SatelliteKey: key.String()}}
	}); err != nil {
		t.Fatal(err)
	}
	const playlist = "/stream/camera/30/HLS_TEST.m3u8"
	b := visit(t, s)
	if got := b.do("GET", playlist, "*/*", ""); got.Code != 401 || heard != nil {
		t.Fatalf("not logged in: %d, the satellite heard %v", got.Code, heard)
	}
	if got := b.login(testAdminPassword); got != 200 {
		t.Fatalf("login: %d", got)
	}
	if got := b.do("GET", playlist, "*/*", ""); got.Code != 200 || got.Body.String() != "#EXTM3U" {
		t.Fatalf("with the cookie: %d %s", got.Code, got.Body)
	}
	if strings.Contains(heard.Get("Cookie"), b.cookie.Value) {
		t.Error("the visitor's cookie went to the satellite")
	}
	// What the satellite heard opens nothing here.
	given := strings.TrimPrefix(heard.Get("Cookie"), sessionCookie+"=")
	if got := (&browser{t: t, h: b.h, cookie: &http.Cookie{Name: sessionCookie, Value: given}}).status(); got != 401 {
		t.Errorf("the satellite's cookie here: %d", got)
	}

	req := httptest.NewRequest("GET", playlist, nil)
	req.SetBasicAuth("admin", testAdminPassword)
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	if rec.Code != 200 || heard.Get("Authorization") != "" {
		t.Errorf("with the password: %d, the satellite heard %q", rec.Code, heard.Get("Authorization"))
	}

	// Reached directly, the satellite still wants the password.
	if resp, err := http.Get(sat.URL + "/stream/HLS_TEST.m3u8"); err != nil || resp.StatusCode != 401 {
		t.Errorf("straight to the satellite: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}
	// Refused there: said so, without asking the visitor for a password.
	for name, refuse := range map[string]func(){
		"another key":  func() { satAdmin(hash, satellite.Key{9}) },
		"old password": func() { satAdmin("$2a$10$old", key) },
	} {
		refuse()
		if got := b.do("GET", playlist, "*/*", ""); got.Code != http.StatusBadGateway || got.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: %d, WWW-Authenticate %q", name, got.Code, got.Header().Get("WWW-Authenticate"))
		}
	}
}

// live.mp4 has no end: this server's deadline, for reading a request, must
// not cut it.
func TestSatelliteStreamEndless(t *testing.T) {
	const pieces = 6
	sat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range pieces {
			_, _ = w.Write([]byte("x"))
			_ = http.NewResponseController(w).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer sat.Close()
	hub := httptest.NewUnstartedServer(newTestServer(t, []camera.Sensor{{ID: 30, Type: "CAM", Host: strings.TrimPrefix(sat.URL, "http://")}}))
	hub.Config.ReadTimeout = 100 * time.Millisecond
	hub.Start()
	defer hub.Close()
	resp, err := http.Get(hub.URL + "/stream/camera/30/live.mp4")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got, err := io.ReadAll(resp.Body); err != nil || len(got) != pieces {
		t.Errorf("%d pieces of %d, %v", len(got), pieces, err)
	}
}
