package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/vpn"
)

type fakeVPN struct {
	status  vpn.Status
	host    string
	enabled bool
	err     error
	did     string
}

func (f *fakeVPN) Status() vpn.Status { return f.status }
func (f *fakeVPN) Enable(_ context.Context, on bool) error {
	f.enabled = on
	f.did += "enable "
	return f.err
}
func (f *fakeVPN) Check(context.Context)            { f.did += "check " }
func (f *fakeVPN) PortOpened(context.Context) error { f.did += "opened "; return f.err }
func (f *fakeVPN) SetHost(h string) error           { f.host = h; return f.err }
func (f *fakeVPN) AddPhone(name string) (int, string, error) {
	f.did += "add:" + name + " "
	return 2, "[Interface]\nPrivateKey = x\n", f.err
}
func (f *fakeVPN) RenewPhone(int) (string, error) { f.did += "renew "; return "[Interface]\n", f.err }
func (f *fakeVPN) RemovePhone(int) error          { f.did += "remove "; return f.err }

func TestVPN(t *testing.T) {
	v := &fakeVPN{status: vpn.Status{State: vpn.Ready, Phones: []vpn.Phone{}}}
	s, _ := newTestServerAndMux(t, nil)
	s.SetVPN(v)
	mux, err := s.routes()
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		v.did = ""
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	if rec := call("PUT", "/api/v1/vpn", `{"enabled":true}`); rec.Code != http.StatusConflict || v.did != "" {
		t.Errorf("enabled without a password: %d %s", rec.Code, v.did)
	}
	if err := s.store.Update(func(c *config.Config) { c.Admin.PasswordHash = "$2a$hash" }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body string
		want               int
		did                string
	}{
		{"GET", "/api/v1/vpn", "", 200, ""},
		{"PUT", "/api/v1/vpn", `{"enabled":true}`, 200, "enable "},
		{"PUT", "/api/v1/vpn", `{"port_opened":true}`, 200, "opened "},
		{"PUT", "/api/v1/vpn", `{}`, 400, ""},
		{"POST", "/api/v1/commands/vpn/check", "", 200, "check "},
		{"POST", "/api/v1/vpn/phones", `{"name":"Camille"}`, 200, "add:Camille "},
		{"PUT", "/api/v1/vpn/phones/2", "", 200, "renew "},
		{"PUT", "/api/v1/vpn/phones/x", "", 400, ""},
		{"DELETE", "/api/v1/vpn/phones/2", "", 200, "remove "},
	} {
		if rec := call(tc.method, tc.path, tc.body); rec.Code != tc.want || v.did != tc.did {
			t.Errorf("%s %s %s = %d %q, want %d %q", tc.method, tc.path, tc.body, rec.Code, v.did, tc.want, tc.did)
		}
	}

	rec := call("POST", "/api/v1/vpn/phones", `{"name":"Camille"}`)
	var got struct{ Config, QR string }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !strings.HasPrefix(got.Config, "[Interface]") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("phone: %v %+v", err, got)
	}
	svg, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got.QR, "data:image/svg+xml;base64,"))
	if err != nil || !strings.HasPrefix(string(svg), "<svg ") {
		t.Errorf("QR code: %v %.40s", err, svg)
	}

	for err, want := range map[error]int{vpn.ErrName: 400, vpn.ErrNotReady: 409, vpn.ErrTooMany: 409, errors.New("x"): 500} {
		v.err = err
		if rec := call("POST", "/api/v1/vpn/phones", `{"name":"a"}`); rec.Code != want || strings.Contains(rec.Body.String(), "PrivateKey") {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
	}
}

// TestPasswordStaysWithVPN: it cannot go while phones come in from outside.
func TestPasswordStaysWithVPN(t *testing.T) {
	s, mux := newTestServerAndMux(t, nil)
	if err := s.store.Update(func(c *config.Config) { c.Admin.PasswordHash, c.VPN.Enabled = "$2a$hash", true }); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/v1/config/admin", nil))
	if rec.Code != http.StatusConflict || !s.store.Get().Admin.AuthEnabled() {
		t.Errorf("password removed: %d", rec.Code)
	}
}
