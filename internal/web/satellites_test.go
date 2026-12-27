package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

// TestAnnounceSatellite: the satellite's key opens that route and no other,
// admin password or not.
func TestAnnounceSatellite(t *testing.T) {
	s, mux := newTestServerAndMux(t, []camera.Sensor{{ID: 30, Type: "CAM"}})
	if err := s.store.Update(func(c *config.Config) {
		c.Admin.PasswordHash = "$2a$hash"
		c.HomeKit = config.HomeKitConfig{Enabled: true, Pin: "11122333", Camera: config.HomeKitCameraConfig{Enabled: true}}
	}); err != nil {
		t.Fatal(err)
	}
	s.SetSatelliteUpdate(func() (string, bool) { return "v2", true })
	h := s.handler(mux)
	for _, tc := range []struct {
		method, path, auth string
		want               int
	}{
		{"POST", satellite.AnnouncePath, "Bearer good", http.StatusOK},
		{"POST", satellite.AnnouncePath, "Bearer bad", http.StatusUnauthorized},
		{"POST", satellite.AnnouncePath, "", http.StatusUnauthorized},
		{"GET", "/api/v1/sensors", "Bearer good", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"version":"v1"}`))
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
