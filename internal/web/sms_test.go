package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/freesms"
)

type fakeSMS struct {
	cfg config.SMSConfig
	err error
}

func (f *fakeSMS) SetConfig(cfg config.SMSConfig) { f.cfg = cfg }
func (f *fakeSMS) Test(context.Context) error     { return f.err }
func (f *fakeSMS) Error() string {
	if f.err != nil {
		return f.err.Error()
	}
	return ""
}

func TestSMS(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	s := NewServer(&stubCamera{}, store, func() bool { return false }, &MQTTCallbacks{},
		fstest.MapFS{"static/index.html": &fstest.MapFile{Data: []byte("ui")}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sms := &fakeSMS{}
	s.SetSMS(sms)
	mux, err := s.routes()
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	for _, bad := range []string{
		`{"enabled":true}`, `{"enabled":true,"user":"12345678"}`, `{"user":"+33612345678"}`,
		`{"user":"moi@free.fr"}`, `{"pass":"a b"}`, `{"events":"some"}`, `nope`,
	} {
		if code, _ := do("PUT", "/config/sms", bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if store.Get().SMS != (config.SMSConfig{}) || sms.cfg.User != "" {
		t.Fatal("a refused config was applied")
	}
	if code, body := do("PUT", "/config/sms", `{"enabled":true,"user":" 12345678 ","pass":"s3cret"}`); code != http.StatusOK || strings.Contains(body, "reboot") {
		t.Fatalf("%d %s", code, body)
	}
	// What a client reads back can be written as is.
	if code, body := do("PUT", "/config/sms", `{"pass":"********","events":"all"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	want := config.SMSConfig{Enabled: true, User: "12345678", Pass: "s3cret", Events: "all"}
	if store.Get().SMS != want || sms.cfg != want {
		t.Errorf("stored %+v, applied %+v", store.Get().SMS, sms.cfg)
	}
	if code, body := do("POST", "/commands/sms/test", ""); code != http.StatusOK {
		t.Errorf("test: %d %s", code, body)
	}
	sms.err = fmt.Errorf("%w", freesms.ErrRefused)
	if code, body := do("POST", "/commands/sms/test", ""); code != http.StatusBadGateway || !strings.Contains(body, "refusé par Free") {
		t.Errorf("test refused: %d %s", code, body)
	}
	for _, path := range []string{"/config", "/config/sms"} {
		if code, body := do("GET", path, ""); code != http.StatusOK || strings.Contains(body, "s3cret") || !strings.Contains(body, "12345678") || !strings.Contains(body, "refusé par Free") {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
	}
}
