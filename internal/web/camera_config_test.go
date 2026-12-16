package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestCameraConfig: the rotation PUT is the one read back, and a body
// without it changes nothing.
func TestCameraConfig(t *testing.T) {
	h := newTestServer(t, nil)
	for _, step := range []struct {
		method, body string
		code         int
		want         string
	}{
		{"GET", "", http.StatusOK, `"upside_down":false`},
		{"PUT", `{"upside_down":true}`, http.StatusOK, `"upside_down":true`},
		{"PUT", `{}`, http.StatusBadRequest, "upside_down"},
		{"PUT", `{"upside_down":`, http.StatusBadRequest, "JSON"},
		{"GET", "", http.StatusOK, `"upside_down":true`},
		{"PUT", `{"upside_down":false}`, http.StatusOK, `"upside_down":false`},
		{"GET", "", http.StatusOK, `"upside_down":false`},
	} {
		code, body := kpdRequest(t, h, step.method, "/api/v1/config/camera", step.body)
		if code != step.code || !strings.Contains(body, step.want) {
			t.Errorf("%s %s = %d %s, want %d with %s", step.method, step.body, code, body, step.code, step.want)
		}
	}
}
