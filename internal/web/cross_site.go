package web

import (
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/caligone/openqiara/internal/config"
)

// blockOtherSites keeps the websites a user has open in their browser from
// driving the camera: the browser sits on the LAN, so any page could ask it
// to disarm the alarm. Requests that do not come from a browser carry no
// Origin and go through.
//
//   - An order (POST, PUT, DELETE) from another site's page is refused. A GET
//     is served, but with no CORS header the browser hides it from the page.
//   - Without an admin password, so is any request naming the camera by a
//     domain that is not a home network's: a site can point its own domain at
//     the camera's IP (DNS rebinding) and pass for the camera's page. With a
//     password, that site has no credentials to send, and a reverse proxy
//     under its own domain keeps working.
func blockOtherSites(store *config.Store, log *slog.Logger, next http.Handler) http.Handler {
	crossOrigin := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := crossOrigin.Check(r); err != nil {
			log.Warn("order from another site refused", "path", r.URL.Path)
			writeErr(w, http.StatusForbidden, "ordre refusé : il vient d'un autre site que la page de la caméra")
			return
		}
		if !store.Get().Admin.AuthEnabled() && !fromCamera(r) && !homeName(r.Host) {
			writeErr(w, http.StatusForbidden, "adresse refusée : ouvrez http://openqiara.local ou l'adresse IP de la caméra, ou choisissez d'abord un mot de passe dans les réglages")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// guardFrames keeps other pages from showing this one in a frame: a trap page
// could have the user click "disarm" unseen, and the order would come from
// the camera's own page.
func guardFrames(store *config.Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !store.Get().Web.AllowFraming {
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		}
		next.ServeHTTP(w, r)
	})
}

// fromCamera tells whether the request comes from the camera itself: boot.sh
// points the vendor daemons' dead cloud, by its name, at openqiarad.
func fromCamera(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

// homeDomains are the domains routers give their network. None can be bought,
// unlike .box.
var homeDomains = []string{"local", "lan", "home", "internal", "localdomain", "home.arpa"}

// homeName tells whether a Host header is an IP address, a bare name or a
// name of the home network, none of which a website can own.
func homeName(hostPort string) bool {
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return true
	}
	return slices.ContainsFunc(homeDomains, func(d string) bool { return strings.HasSuffix(host, "."+d) })
}
