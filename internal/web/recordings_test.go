package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/satellite"
)

// TestEraseRecordings: the main camera erases its own, a satellite is asked
// once, on its next announce.
func TestEraseRecordings(t *testing.T) {
	erased := make(chan struct{}, 5)
	old := eraseCard
	eraseCard = func() error { erased <- struct{}{}; return nil }
	t.Cleanup(func() { eraseCard = old })
	s, h := newTestServerAndMux(t, []camera.Sensor{{ID: 2, Type: "DWS"}, {ID: 30, Type: "CAM"}, {ID: 31, Type: "CAM", Main: true}})
	ask := func(body string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/commands/recordings/erase", strings.NewReader(body)))
		return rec.Code
	}
	for _, tc := range []struct {
		body string
		code int
		here bool
	}{
		{`{}`, 400, false}, // never guessed
		{`{"sensorId":30}`, 400, false},
		{`{"sensor_id":31}`, 200, true},
		{`{"sensor_id":30}`, 200, false},
		{`{"sensor_id":2}`, 404, false},
		{`{"sensor_id":9}`, 404, false},
		{`no`, 400, false},
	} {
		if code := ask(tc.body); code != tc.code {
			t.Errorf("%s: %d, want %d", tc.body, code, tc.code)
		}
		wait := 50 * time.Millisecond
		if tc.here {
			wait = 2 * time.Second
		}
		select {
		case <-erased:
			if !tc.here {
				t.Errorf("%s: the main camera's erased", tc.body)
			}
		case <-time.After(wait):
			if tc.here {
				t.Errorf("%s: nothing erased", tc.body)
			}
		}
	}

	if !s.takeErase(30) {
		t.Error("satellite not asked")
	}
	if s.takeErase(30) || s.takeErase(29) {
		t.Error("asked twice, or without the user asking")
	}
	// Unplugged when it was asked, back weeks later.
	if code := ask(`{"sensor_id":30}`); code != 200 {
		t.Fatal(code)
	}
	s.eraseOn[30] = time.Now().Add(-satellite.AnnounceTimeout)
	if s.takeErase(30) {
		t.Error("an old request still erases")
	}
}
