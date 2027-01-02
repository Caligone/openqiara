package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/web"
)

// browser talks to the camera as a browser does: it keeps its cookie.
type browser struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
}

func (b *browser) do(method, path, accept, body string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "192.168.1.30"
	req.Header.Set("Accept", accept)
	if b.cookie != nil {
		req.AddCookie(b.cookie)
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if b.cookie = c; c.MaxAge < 0 {
			b.cookie = nil
		}
	}
	return rec
}

func (b *browser) open(path string) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.do("GET", path, "text/html,application/xhtml+xml", "")
}

func (b *browser) status() int { b.t.Helper(); return b.do("GET", "/api/v1/status", "*/*", "").Code }

func (b *browser) login(password string) int {
	b.t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password})
	return b.do("POST", sessionPath, "*/*", string(body)).Code
}

// loginServer is a camera with a password, and the real pages.
func loginServer(t *testing.T) *Server {
	t.Helper()
	s, _ := newTestServerAndMux(t, nil)
	s.staticFS = web.StaticFiles
	hash, err := config.HashAdminPassword(testAdminPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.Update(func(c *config.Config) { c.Admin.PasswordHash = hash }); err != nil {
		t.Fatal(err)
	}
	return s
}

func visit(t *testing.T, s *Server) *browser {
	t.Helper()
	mux, err := s.routes()
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, h: s.handler(mux)}
}

func TestLogin(t *testing.T) {
	s := loginServer(t)
	b := visit(t, s)

	rec := b.open("/")
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `id="login"`) || rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("the page, not logged in: %d, WWW-Authenticate %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	for _, path := range []string{"/admin.css", "/icons/icon-192.png"} {
		if got := b.do("GET", path, "*/*", "").Code; got != 200 {
			t.Errorf("%s, which the login page shows: %d", path, got)
		}
	}
	if got := b.login(""); got != 401 || b.cookie != nil {
		t.Errorf("no password: %d, cookie %v", got, b.cookie)
	}
	if got := b.login("faux"); got != 401 || b.cookie != nil {
		t.Errorf("wrong password: %d, cookie %v", got, b.cookie)
	}
	if got := b.login(testAdminPassword); got != 200 || b.cookie == nil {
		t.Fatalf("right password: %d, cookie %v", got, b.cookie)
	}
	if c := b.cookie; !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie %+v", c)
	}
	if got := b.status(); got != 200 {
		t.Errorf("logged in: %d", got)
	}
	if got := b.open("/"); got.Code != 200 || strings.Contains(got.Body.String(), `id="login"`) {
		t.Errorf("the page, logged in: %d", got.Code)
	}
	if got := b.login(""); got != 200 {
		t.Errorf("logged in already: %d", got)
	}

	// The camera restarts: the configuration is all it keeps.
	again := visit(t, NewServer(s.cam, s.store, s.mqttOK, s.mqttCB, s.staticFS, s.log))
	again.cookie = b.cookie
	if got := again.status(); got != 200 {
		t.Errorf("after a restart: %d", got)
	}

	if b.do("DELETE", sessionPath, "*/*", ""); b.cookie != nil || b.status() != 401 {
		t.Errorf("logged out, cookie %v", b.cookie)
	}
}

// TestBasicAuthKept: what is not a browser goes on as before.
func TestBasicAuthKept(t *testing.T) {
	s := loginServer(t)
	h := visit(t, s).h
	for name, tc := range map[string]struct {
		accept, password string
		code             int
		challenge        bool
	}{
		"a player asks without":        {"*/*", "", 401, true},
		"a script":                     {"*/*", testAdminPassword, 200, false},
		"a browser that remembers it":  {"text/html", testAdminPassword, 200, false},
		"a browser, with an older one": {"text/html", "ancien", 401, true},
	} {
		req := httptest.NewRequest("GET", "http://192.168.1.30/api/v1/status", nil)
		req.Header.Set("Accept", tc.accept)
		if tc.password != "" {
			req.SetBasicAuth("admin", tc.password)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if challenge := rec.Header().Get("WWW-Authenticate") != ""; rec.Code != tc.code || challenge != tc.challenge {
			t.Errorf("%s: %d, challenge %v", name, rec.Code, challenge)
		}
	}
	// In another site's frame, no cookie is sent: the browser asks itself.
	if err := s.store.Update(func(c *config.Config) { c.Web.AllowFraming = true }); err != nil {
		t.Fatal(err)
	}
	if rec := visit(t, s).open("/"); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("in a frame: %d, no challenge", rec.Code)
	}
}

func TestSessionRefused(t *testing.T) {
	s := loginServer(t)
	b := visit(t, s)
	if got := b.login(testAdminPassword); got != 200 {
		t.Fatalf("login: %d", got)
	}
	good, admin := b.cookie.Value, s.store.Get().Admin
	_, signature, _ := strings.Cut(good, ".")
	sign := func(until time.Time, admin config.AdminConfig) string {
		expiry := fmt.Sprint(until.Unix())
		return expiry + "." + signSession(admin, expiry)
	}
	otherKey := admin
	otherKey.SessionKey = "another camera's"
	tomorrow := time.Now().Add(24 * time.Hour)
	for name, value := range map[string]string{
		"empty":           "",
		"not ours":        "hello",
		"made longer":     fmt.Sprint(tomorrow.Add(sessionLife).Unix()) + "." + signature,
		"over":            sign(time.Now().Add(-time.Second), admin),
		"another camera":  sign(tomorrow, otherKey),
		"without a key":   sign(tomorrow, config.AdminConfig{PasswordHash: admin.PasswordHash}),
		"signed, no date": "." + signSession(admin, ""),
	} {
		b.cookie = &http.Cookie{Name: sessionCookie, Value: value}
		rec := b.do("GET", "/api/v1/status", "*/*", "")
		// The page reloads, and the login page comes: no browser window.
		if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s: %d, WWW-Authenticate %q", name, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}
	// Without a key drawn yet, nobody can sign.
	if err := s.store.Update(func(c *config.Config) { c.Admin.SessionKey = "" }); err != nil {
		t.Fatal(err)
	}
	b.cookie = &http.Cookie{Name: sessionCookie, Value: sign(tomorrow, config.AdminConfig{PasswordHash: admin.PasswordHash})}
	if got := b.status(); got != 401 {
		t.Errorf("signed with an empty key: %d", got)
	}
}

// TestNewPasswordEndsSessions: every browser but the one that changes it.
func TestNewPasswordEndsSessions(t *testing.T) {
	s := loginServer(t)
	here, there := visit(t, s), visit(t, s)
	for _, b := range []*browser{here, there} {
		if got := b.login(testAdminPassword); got != 200 {
			t.Fatalf("login: %d", got)
		}
	}
	if got := here.do("PUT", "/api/v1/config/admin", "*/*", `{"password":"nouveaumdp"}`).Code; got != 200 {
		t.Fatalf("PUT: %d", got)
	}
	if got := here.status(); got != 200 {
		t.Errorf("who changed it: %d", got)
	}
	if got := there.status(); got != 401 {
		t.Errorf("another browser: %d", got)
	}
}

// TestLoginFromOutside: the login page is no way around the home network.
func TestLoginFromOutside(t *testing.T) {
	s, _ := newTestServerAndMux(t, nil)
	h := visit(t, s).h
	for _, path := range []string{"/", "/admin.css", sessionPath} {
		req := httptest.NewRequest("GET", "http://192.168.1.30"+path, nil)
		req.RemoteAddr = "203.0.113.5:5000"
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%s, no password: %d, want 403", path, rec.Code)
		}
	}
}

// TestSessionKeyNotShown: whoever has it signs cookies.
func TestSessionKeyNotShown(t *testing.T) {
	s := loginServer(t)
	b := visit(t, s)
	b.login(testAdminPassword)
	key := s.store.Get().Admin.SessionKey
	if key == "" {
		t.Fatal("no key")
	}
	for _, path := range []string{"/api/v1/config", "/api/v1/config/admin"} {
		if rec := b.do("GET", path, "*/*", ""); rec.Code != 200 || strings.Contains(rec.Body.String(), key) {
			t.Errorf("%s: %d, %s", path, rec.Code, rec.Body)
		}
	}
}

// TestLoginPageMissing: without the file, a plain refusal, never the page.
func TestLoginPageMissing(t *testing.T) {
	s := loginServer(t)
	s.staticFS = fs.FS(fstest.MapFS{"static/index.html": &fstest.MapFile{Data: []byte("<p>alarm")}})
	if rec := visit(t, s).open("/"); rec.Code != 401 || strings.Contains(rec.Body.String(), "alarm") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
