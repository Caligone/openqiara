package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestCameraConfig: a PUT changes only the fields sent, and is read back.
func TestCameraConfig(t *testing.T) {
	h := newTestServer(t, nil)
	for _, step := range []struct {
		method, body string
		code         int
		want         string
	}{
		{"GET", "", http.StatusOK, `{"upside_down":false,"day_night":"auto","brightness":75,"contrast":50,"lightness":55,"saturation":75}`},
		{"PUT", `{"upside_down":true}`, http.StatusOK, `{"upside_down":true,"day_night":"auto","brightness":75,`},
		{"PUT", `{"brightness":40}`, http.StatusOK, `{"upside_down":true,"day_night":"auto","brightness":40,"contrast":50,"lightness":55,"saturation":75}`},
		{"PUT", `{"saturation":100,"contrast":0}`, http.StatusOK, `"brightness":40,"contrast":0,"lightness":55,"saturation":100`},
		{"PUT", `{"day_night":"day"}`, http.StatusOK, `"day_night":"day","brightness":40,"contrast":0,`},
		{"PUT", `{"day_night":"dusk"}`, http.StatusBadRequest, "day_night"},
		{"PUT", `{}`, http.StatusBadRequest, "aucun réglage"},
		{"PUT", `{"lightness":101}`, http.StatusBadRequest, "lightness"},
		{"PUT", `{"brightness":-1}`, http.StatusBadRequest, "brightness"},
		{"PUT", `{"upside_down":`, http.StatusBadRequest, "JSON"},
		{"GET", "", http.StatusOK, `{"upside_down":true,"day_night":"day","brightness":40,"contrast":0,"lightness":55,"saturation":100}`},
		{"PUT", `{"upside_down":false}`, http.StatusOK, `"upside_down":false`},
		{"GET", "", http.StatusOK, `{"upside_down":false,"day_night":"day","brightness":40,`},
	} {
		code, body := kpdRequest(t, h, step.method, "/api/v1/config/camera", step.body)
		if code != step.code || !strings.Contains(body, step.want) {
			t.Errorf("%s %s = %d %s, want %d with %s", step.method, step.body, code, body, step.code, step.want)
		}
	}
}
