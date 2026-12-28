package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/caligone/openqiara/internal/config"
)

type armedAway struct{}

func (armedAway) Snapshot() AlarmSnapshot       { return AlarmSnapshot{State: "armed_away"} }
func (armedAway) HandleCommand(string)          {}
func (armedAway) SetTimings(_, _ time.Duration) {}

// TestAlarmModeWaitsForReboot: a new mode is saved and says it needs a
// reboot; until then the page shows the alarm that really runs.
func TestAlarmModeWaitsForReboot(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	s := NewServer(&stubCamera{}, store, func() bool { return false }, &MQTTCallbacks{},
		fstest.MapFS{"static/index.html": &fstest.MapFile{Data: []byte("ui")}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetAlarmProvider(armedAway{})
	mux, err := s.routes()
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d", method, path, rec.Code)
		}
		return rec.Body.String()
	}

	for _, st := range []struct {
		body   string
		reboot bool
	}{
		{`{"mode":"standalone"}`, false},
		{`{"mode":"alarmo"}`, true},
		{`{"siren_sounds":"all"}`, true}, // still waiting
		{`{"mode":"standalone"}`, false}, // back to the one in service
		{`{"mode":"alarmo"}`, true},
	} {
		if got := call("PUT", "/api/v1/config/alarm", st.body); strings.Contains(got, "reboot_required") != st.reboot {
			t.Errorf("%s: %s, reboot wanted: %v", st.body, got, st.reboot)
		}
	}
	if got := call("GET", "/api/v1/config/alarm", ""); !strings.Contains(got, `"mode":"alarmo"`) || !strings.Contains(got, `"mode_in_service":"standalone"`) {
		t.Errorf("config %s, want alarmo saved and standalone in service", got)
	}
	if got := call("GET", "/api/v1/alarm", ""); !strings.Contains(got, "armed_away") {
		t.Errorf("alarm %s, want armed_away", got)
	}
}
