package web

import (
	"encoding/json"
	"net/http"
)

// The setting lives in hlcamd, not in our config: read and written there.
func (s *Server) handleGetCameraConfig(w http.ResponseWriter, _ *http.Request) {
	on, err := s.cam.UpsideDown()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "échec lecture des réglages vidéo: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"upside_down": on})
}

func (s *Server) handleUpdateCameraConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UpsideDown *bool `json:"upside_down"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	if body.UpsideDown == nil {
		writeErr(w, http.StatusBadRequest, "champ 'upside_down' requis")
		return
	}
	if err := s.cam.SetUpsideDown(r.Context(), *body.UpsideDown); err != nil {
		writeErr(w, http.StatusInternalServerError, "échec rotation de l'image: "+err.Error())
		return
	}
	s.log.Info("image rotation set", "upside_down", *body.UpsideDown)
	writeJSON(w, http.StatusOK, map[string]any{"upside_down": *body.UpsideDown})
}
