package web

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

// handleAnnounceSatellite hears a satellite camera (#96) and gives it the
// settings it shares with this one. Its key, received over the radio, stands
// for the admin password it does not have (basicAuth lets it in): each proves
// to the other that it holds it (satellite.Exchange).
func (s *Server) handleAnnounceSatellite(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "corps illisible")
		return
	}
	// Up to v0.1.0-rc.42, a satellite sends its key as it is. It still gets its
	// answer: that is how it learns which release to install.
	key, old := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var e satellite.Exchange
	if !old {
		var challenge string
		var ok bool
		e, challenge, ok = s.challenges.Check(s.satelliteKeys(), r.Header.Get("Authorization"), body)
		if challenge != "" {
			w.Header().Set(satellite.ChallengeHeader, challenge)
		}
		if !ok {
			writeErr(w, http.StatusUnauthorized, "preuve de la clé de caméra requise")
			return
		}
		key = e.Key().String()
	}
	var a satellite.Announce
	if err := json.Unmarshal(body, &a); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "adresse illisible")
		return
	}
	id, ok := s.cam.AnnounceSatellite(key, host, a)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "caméra inconnue")
		return
	}
	cfg := s.store.Get()
	label := ""
	if i := slices.IndexFunc(cfg.Sensors, func(se config.SensorEntry) bool { return se.ID == id }); i >= 0 {
		label = cfg.Sensors[i].Label
	}
	set := satellite.Settings{
		Name:              cmp.Or(label, fmt.Sprintf("Caméra %d", id)),
		HomeKitEnabled:    cfg.HomeKit.Enabled && cfg.HomeKit.Camera.Enabled,
		HomeKitPin:        cfg.HomeKit.Pin,
		AdminPasswordHash: cfg.Admin.PasswordHash,
		EraseRecordings:   s.takeErase(id),
	}
	if s.satelliteUpdate != nil {
		set.Release, set.MayReboot = s.satelliteUpdate()
	}
	answer, err := json.Marshal(set)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "réponse impossible")
		return
	}
	if !old {
		w.Header().Set(satellite.ProofHeader, e.Prove(answer))
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(answer)
}

func (s *Server) satelliteKeys() (keys []satellite.Key) {
	for _, se := range s.store.Get().Sensors {
		if k, err := satellite.ParseKey(se.SatelliteKey); se.Type == "CAM" && err == nil {
			keys = append(keys, k)
		}
	}
	return keys
}

func (s *Server) isMainCamera(id int) bool {
	return slices.ContainsFunc(s.cam.CachedSensors(), func(c camera.Sensor) bool { return c.ID == id && c.Main })
}

// satelliteAddr is where satellite camera id is on the network, "" while it
// is not heard. ok is false for any other sensor.
func (s *Server) satelliteAddr(id int) (host string, ok bool) {
	for _, c := range s.cam.CachedSensors() {
		if c.ID == id && c.Type == "CAM" && !c.Main {
			return c.Host, true
		}
	}
	return "", false
}

func (s *Server) startSatelliteStream(w http.ResponseWriter, r *http.Request, id int) {
	host, ok := s.satelliteAddr(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "aucune caméra avec cet identifiant")
		return
	}
	if host == "" {
		writeErr(w, http.StatusConflict, "cette caméra n'est pas sur le réseau")
		return
	}
	if err := s.cam.SetSatelliteShutter(r.Context(), id, true); err != nil {
		s.log.Warn("satellite's shutter open failed (continuing)", "id", id, "error", err)
	}
	base := fmt.Sprintf("/stream/camera/%d/HLS_TEST.m3u8", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hls": base, "720": base})
}

// satelliteStreams waits for a satellite's first image, 25 s at most there.
var satelliteStreams = &http.Transport{ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 30 * time.Second}

// hubSession is how long the hub's cookie is good on a satellite. Someone who
// listens to the network may use it again until then, and the two cameras'
// clocks may differ by as much.
const hubSession = 5 * time.Minute

// hubCookie lets this camera in on satellite id, whose web server asks for
// the same password: whoever logged in here on the page sent none. nil without
// a password, or a key.
func (s *Server) hubCookie(id int) *http.Cookie {
	cfg := s.store.Get()
	i := slices.IndexFunc(cfg.Sensors, func(se config.SensorEntry) bool { return se.ID == id })
	if i < 0 || !cfg.Admin.AuthEnabled() {
		return nil
	}
	k, err := satellite.ParseKey(cfg.Sensors[i].SatelliteKey)
	if err != nil {
		return nil
	}
	admin := config.AdminConfig{PasswordHash: cfg.Admin.PasswordHash, SessionKey: k.SessionKey()}
	return &http.Cookie{Name: sessionCookie, Value: newSession(admin, hubSession)}
}

var errSatelliteRefused = errors.New("refused: clocks apart, or a new password it does not have yet")

// handleSatelliteStream passes on a satellite's video, so that a page, or a
// phone let in from outside, only has to reach this camera. What the visitor
// proved themselves with stays here.
func (s *Server) handleSatelliteStream(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	host, ok := s.satelliteAddr(id)
	if !ok || host == "" {
		writeErr(w, http.StatusNotFound, "cette caméra n'est pas sur le réseau")
		return
	}
	(&httputil.ReverseProxy{
		Transport: satelliteStreams,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: "http", Host: host, Path: "/stream/" + r.PathValue("file"), RawQuery: p.In.URL.RawQuery}
			p.Out.Host = ""
			p.Out.Header.Del("Authorization")
			p.Out.Header.Del("Cookie")
			if c := s.hubCookie(id); c != nil {
				p.Out.AddCookie(c)
			}
		},
		// Its 401 is about this camera, not the visitor: the browser would ask
		// them for the password again.
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode == http.StatusUnauthorized {
				return errSatelliteRefused
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, errSatelliteRefused) {
				s.log.Warn("satellite's stream", "id", id, "error", err)
				writeErr(w, http.StatusBadGateway, "cette caméra refuse la principale : vérifiez que les deux sont à l'heure, ou réessayez dans une minute si le mot de passe vient de changer")
				return
			}
			s.log.Debug("satellite's stream", "id", id, "error", err)
			writeErr(w, http.StatusBadGateway, "cette caméra ne répond pas")
		},
	}).ServeHTTP(w, r)
}
