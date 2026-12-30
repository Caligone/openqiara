package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"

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
