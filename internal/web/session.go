package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caligone/openqiara/internal/config"
)

// A browser logs in on a page (login.html) and keeps a cookie; anyone else
// sends the password with each request (Basic auth). Some browsers are not
// allowed Basic auth by the company that manages them (#188).
//
// The camera remembers no session. The cookie says until when it is good, and
// its signature that the camera wrote it: "<unix time>.<HMAC-SHA256>". The
// admin password's hash is signed too, so a new password ends every session.
const (
	sessionPath   = "/api/v1/session"
	sessionCookie = "openqiara_session"
	sessionLife   = 90 * 24 * time.Hour
)

// signSession signs expiry with the camera's own key. The password's hash
// alone would not do as a key: the satellite cameras have it too.
func signSession(admin config.AdminConfig, expiry string) string {
	m := hmac.New(sha256.New, []byte(admin.SessionKey))
	m.Write([]byte(expiry + "." + admin.PasswordHash))
	return hex.EncodeToString(m.Sum(nil))
}

// loggedIn tells whether r carries a cookie of this camera, still good.
func loggedIn(admin config.AdminConfig, r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || admin.SessionKey == "" || admin.PasswordHash == "" {
		return false
	}
	expiry, signature, _ := strings.Cut(c.Value, ".")
	if !hmac.Equal([]byte(signature), []byte(signSession(admin, expiry))) {
		return false
	}
	until, err := strconv.ParseInt(expiry, 10, 64)
	return err == nil && time.Now().Unix() < until
}

// ensureSessionKey draws the key at the first session, and keeps it: a
// restart logs nobody out.
func ensureSessionKey(cfg *config.Config) {
	if cfg.Admin.SessionKey == "" {
		cfg.Admin.SessionKey = rand.Text()
	}
}

func setSessionCookie(w http.ResponseWriter, value string, life time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: int(life.Seconds()),
		HttpOnly: true,                    // out of the page's scripts' reach
		SameSite: http.SameSiteStrictMode, // not sent with another site's requests
		// Not Secure: the camera speaks plain HTTP.
	})
}

func startSession(w http.ResponseWriter, admin config.AdminConfig) {
	setSessionCookie(w, newSession(admin, sessionLife), sessionLife)
}

// newSession is a cookie's value, good for life.
func newSession(admin config.AdminConfig, life time.Duration) string {
	expiry := strconv.FormatInt(time.Now().Add(life).Unix(), 10)
	return expiry + "." + signSession(admin, expiry)
}

// handleLogin gives a cookie for the password. Without a password, it tells
// whether the browser is logged in already: a cookie is not sent when the page
// is opened by a link of another site, and the login page asks again.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	admin := s.store.Get().Admin
	if body.Password == "" && (loggedIn(admin, r) || !admin.AuthEnabled()) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	// No WWW-Authenticate: the browser would open its own window.
	if body.Password == "" || !passwordOK(s.store, &s.auth, r, body.Password) {
		writeErr(w, http.StatusUnauthorized, "mot de passe incorrect")
		return
	}
	if admin.SessionKey == "" {
		if err := s.store.Update(ensureSessionKey); err != nil {
			writeErr(w, http.StatusInternalServerError, "échec sauvegarde: "+err.Error())
			return
		}
	}
	startSession(w, s.store.Get().Admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleLogout has this browser forget its cookie.
func (s *Server) handleLogout(w http.ResponseWriter, _ *http.Request) {
	setSessionCookie(w, "", -time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// beforeLogin tells what anyone may get to log in: the session itself, and
// what the login page is made of.
func beforeLogin(path string) bool {
	return path == sessionPath || path == "/admin.css" || strings.HasPrefix(path, "/icons/")
}

// wantsPage tells a browser opening an address from the rest.
func wantsPage(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// serveLogin answers with the login page, whatever the address asked for.
func (s *Server) serveLogin(w http.ResponseWriter) {
	page, err := fs.ReadFile(s.staticFS, "static/login.html")
	if err != nil {
		http.Error(w, "Authentification requise", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write(page)
}
