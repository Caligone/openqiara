package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

// handleAnnounceSatellite hears a satellite camera (#96) and gives it the
// settings it shares with this one. Its key, received over the radio,
// stands for the admin password it does not have (basicAuth lets it in).
func (s *Server) handleAnnounceSatellite(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		writeErr(w, http.StatusUnauthorized, "clé de caméra requise")
		return
	}
	var a satellite.Announce
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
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
	writeJSON(w, http.StatusOK, set)
}
