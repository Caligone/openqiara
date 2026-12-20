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
	"testing/fstest"

	"github.com/caligone/openqiara/internal/config"
)

// TestUpdateAlarm_Options : shutter_follows et camera_triggers se
// sauvegardent et se relisent par l'API, une valeur inconnue est refusée,
// et un PUT qui ne les mentionne pas les laisse telles quelles.
func TestUpdateAlarm_Options(t *testing.T) {
	for _, tc := range []struct {
		key   string
		saved func(config.Config) string
	}{
		{"shutter_follows", func(c config.Config) string { return c.Alarm.ShutterFollows }},
		{"camera_triggers", func(c config.Config) string { return c.Alarm.CameraTriggers }},
	} {
		t.Run(tc.key, func(t *testing.T) { testAlarmOption(t, tc.key, tc.saved) })
	}
}

func testAlarmOption(t *testing.T, key string, saved func(config.Config) string) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	s := NewServer(&stubCamera{}, store,
		func() bool { return false }, &MQTTCallbacks{},
		fstest.MapFS{"static/index.html": &fstest.MapFile{Data: []byte("ui")}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	mux, err := s.routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	h := s.basicAuth(mux)

	put := func(body string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config/alarm", strings.NewReader(body)))
		return rec.Code
	}
	get := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/config/alarm", nil))
		var got map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatalf("GET : %v", err)
		}
		v, _ := got[key].(string)
		return v
	}
	option := func(v string) string { return `{"` + key + `":"` + v + `"}` }

	if got := get(); got != "none" {
		t.Fatalf("par défaut : %q, attendu none", got)
	}
	for _, v := range []string{"away", "all"} {
		if code := put(option(v)); code != http.StatusOK {
			t.Fatalf("PUT %s = %d", v, code)
		}
		if saved(store.Get()) != v || get() != v {
			t.Fatalf("%s non sauvegardé", v)
		}
	}
	if code := put(`{"wail_duration_seconds":120}`); code != http.StatusOK || get() != "all" {
		t.Fatalf("un PUT sans l'option l'a changée (%d, %q)", code, get())
	}
	if code := put(option("night")); code != http.StatusBadRequest || get() != "all" {
		t.Fatalf("valeur inconnue : %d, option %q", code, get())
	}
	if code := put(option("none")); code != http.StatusOK || get() != "none" {
		t.Fatalf("option non désactivée (%d, %q)", code, get())
	}
}
