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
		{"GET", "", http.StatusOK, `{"upside_down":false,"bitrate":"normal","day_night":"auto","brightness":75,"contrast":50,"lightness":55,"saturation":75,"night_max_shutter_us":14000,"night_max_sensor_gain":8192000,"night_max_isp_gain":16383}`},
		{"PUT", `{"upside_down":true}`, http.StatusOK, `{"upside_down":true,"bitrate":"normal","day_night":"auto","brightness":75,`},
		{"PUT", `{"brightness":40}`, http.StatusOK, `{"upside_down":true,"bitrate":"normal","day_night":"auto","brightness":40,"contrast":50,"lightness":55,"saturation":75,`},
		{"PUT", `{"saturation":100,"contrast":0}`, http.StatusOK, `"brightness":40,"contrast":0,"lightness":55,"saturation":100`},
		{"PUT", `{"day_night":"day"}`, http.StatusOK, `"day_night":"day","brightness":40,"contrast":0,`},
		{"PUT", `{"day_night":"dusk"}`, http.StatusBadRequest, "day_night"},
		{"PUT", `{}`, http.StatusBadRequest, "aucun réglage"},
		{"PUT", `{"lightness":101}`, http.StatusBadRequest, "lightness"},
		{"PUT", `{"brightness":-1}`, http.StatusBadRequest, "brightness"},
		{"PUT", `{"night_max_shutter_us":33000,"night_max_isp_gain":8000}`, http.StatusOK,
			`"saturation":100,"night_max_shutter_us":33000,"night_max_sensor_gain":8192000,"night_max_isp_gain":8000}`},
		{"PUT", `{"night_max_shutter_us":999}`, http.StatusBadRequest, "entre 1000 et 100000"},
		{"PUT", `{"night_max_sensor_gain":8192001}`, http.StatusBadRequest, "night_max_sensor_gain"},
		{"PUT", `{"bitrate":"max"}`, http.StatusBadRequest, "bitrate"},
		{"PUT", `{"bitrate":"normal"}`, http.StatusOK, `"night_max_isp_gain":8000}`}, // unchanged: no reboot
		{"PUT", `{"bitrate":"high"}`, http.StatusOK, `"night_max_isp_gain":8000,"reboot_required":true}`},
		{"PUT", `{"upside_down":`, http.StatusBadRequest, "JSON"},
		{"GET", "", http.StatusOK, `{"upside_down":true,"bitrate":"high","day_night":"day","brightness":40,"contrast":0,"lightness":55,"saturation":100,"night_max_shutter_us":33000,`},
		{"PUT", `{"upside_down":false}`, http.StatusOK, `"upside_down":false`},
		{"PUT", `{"bitrate":"normal"}`, http.StatusOK, `"reboot_required":true`},
		{"GET", "", http.StatusOK, `{"upside_down":false,"bitrate":"normal","day_night":"day","brightness":40,`},
	} {
		code, body := kpdRequest(t, h, step.method, "/api/v1/config/camera", step.body)
		if code != step.code || !strings.Contains(body, step.want) {
			t.Errorf("%s %s = %d %s, want %d with %s", step.method, step.body, code, body, step.code, step.want)
		}
	}
}
