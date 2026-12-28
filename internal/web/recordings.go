package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/recordings"
	"github.com/caligone/openqiara/internal/satellite"
)

// eraseCard is replaced in tests.
var eraseCard = recordings.Card.Erase

// handleEraseRecordings deletes the videos the vendor's app left on a
// camera's card, for good. A satellite is told on its next announce.
func (s *Server) handleEraseRecordings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// SensorID is a camera's, this one's included. Never guessed: what
		// goes does not come back.
		SensorID *int `json:"sensor_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	if body.SensorID == nil {
		writeErr(w, http.StatusBadRequest, "sensor_id requis")
		return
	}
	id := *body.SensorID
	sensors := s.cam.CachedSensors()
	i := slices.IndexFunc(sensors, func(se camera.Sensor) bool { return se.ID == id && se.Type == "CAM" })
	if i < 0 {
		writeErr(w, http.StatusNotFound, "aucune caméra avec cet identifiant")
		return
	}
	s.log.Info("old recordings: erasing asked", "id", id)
	if sensors[i].Main {
		go func() { // thousands of files
			if err := eraseCard(); err != nil {
				s.log.Error("old recordings: not all erased", "error", err)
				return
			}
			s.log.Info("old recordings: erased")
		}()
	} else {
		s.eraseMu.Lock()
		if s.eraseOn == nil {
			s.eraseOn = map[int]time.Time{}
		}
		s.eraseOn[id] = time.Now()
		s.eraseMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// takeErase tells whether satellite id has to erase its recordings, once. A
// camera away when it was asked must not do it weeks later, maybe with another
// card in it.
func (s *Server) takeErase(id int) bool {
	s.eraseMu.Lock()
	defer s.eraseMu.Unlock()
	asked, ok := s.eraseOn[id]
	delete(s.eraseOn, id)
	return ok && time.Since(asked) < satellite.AnnounceTimeout
}
