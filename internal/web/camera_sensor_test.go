package web

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/camera"
)

// TestCameraDetect: what sets the alarm off is set on a camera only, from
// the known kinds, once each; an empty list turns it off.
func TestCameraDetect(t *testing.T) {
	s, h := newTestServerAndMux(t, []camera.Sensor{{ID: 4, Type: "PIR"}, {ID: 8, Type: "CAM", Main: true}})
	put := func(id, body string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/sensors/"+id, strings.NewReader(body)))
		return rec.Code
	}
	for _, tc := range []struct {
		id, body string
		code     int
		want     []string
	}{
		{"8", `{"detect":["pet","human","pet"]}`, http.StatusOK, []string{"human", "pet"}},
		{"8", `{"detect":["car"]}`, http.StatusBadRequest, []string{"human", "pet"}},
		{"4", `{"detect":["human"]}`, http.StatusBadRequest, []string{"human", "pet"}},
		{"8", `{"night_allowed":true}`, http.StatusOK, []string{"human", "pet"}},
		{"8", `{"detect":[]}`, http.StatusOK, nil},
	} {
		if code := put(tc.id, tc.body); code != tc.code {
			t.Errorf("PUT %s %s: %d, want %d", tc.id, tc.body, code, tc.code)
		}
		if got := s.store.Get().Sensors[1].Detect; !slices.Equal(got, tc.want) {
			t.Errorf("after %s: detect %v, want %v", tc.body, got, tc.want)
		}
	}
}

// TestMainCameraNotDeleted: a satellite camera is deleted, the main one
// stays in the config.
func TestMainCameraNotDeleted(t *testing.T) {
	s, h := newTestServerAndMux(t, []camera.Sensor{{ID: 8, Type: "CAM", Main: true}, {ID: 9, Type: "CAM"}})
	for id, want := range map[string]int{"8": http.StatusConflict, "9": http.StatusOK} {
		if code, _ := do(t, h, http.MethodDelete, "/api/v1/sensors/"+id); code != want {
			t.Errorf("DELETE %s: %d, want %d", id, code, want)
		}
	}
	if got := s.store.Get().Sensors; len(got) != 1 || got[0].ID != 8 {
		t.Errorf("sensors left: %+v", got)
	}
}
