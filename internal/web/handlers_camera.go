package web

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/caligone/openqiara/internal/camera"
)

// cameraConfig is the body of /api/v1/config/camera.
type cameraConfig struct {
	UpsideDown bool `json:"upside_down"`
	camera.Picture
}

// The settings live in hlcamd, not in our config: read and written there.
func (s *Server) handleGetCameraConfig(w http.ResponseWriter, _ *http.Request) {
	cfg, err := s.readCameraConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "échec lecture des réglages vidéo: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) readCameraConfig() (cameraConfig, error) {
	on, err := s.cam.UpsideDown()
	if err != nil {
		return cameraConfig{}, err
	}
	p, err := s.cam.Picture()
	if err != nil {
		return cameraConfig{}, err
	}
	return cameraConfig{UpsideDown: on, Picture: p}, nil
}

// pictureLimits bounds each numeric picture setting. hlcamd bounds none of
// its night limits: these keep the exposure under a tenth of a second and
// the gains at most at hlcamd's defaults, the highest values seen working.
var pictureLimits = map[string][2]int{
	"brightness": {0, 100}, "contrast": {0, 100}, "lightness": {0, 100}, "saturation": {0, 100},
	"night_max_shutter_us":  {1000, 100000},
	"night_max_sensor_gain": {1024, 8192000},
	"night_max_isp_gain":    {1, 16383},
}

// handleUpdateCameraConfig changes only the fields sent.
func (s *Server) handleUpdateCameraConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UpsideDown         *bool   `json:"upside_down"`
		DayNight           *string `json:"day_night"`
		Brightness         *int    `json:"brightness"`
		Contrast           *int    `json:"contrast"`
		Lightness          *int    `json:"lightness"`
		Saturation         *int    `json:"saturation"`
		NightMaxShutterUS  *int    `json:"night_max_shutter_us"`
		NightMaxSensorGain *int    `json:"night_max_sensor_gain"`
		NightMaxISPGain    *int    `json:"night_max_isp_gain"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	picture := map[string]*int{
		"brightness": body.Brightness, "contrast": body.Contrast,
		"lightness": body.Lightness, "saturation": body.Saturation,
		"night_max_shutter_us": body.NightMaxShutterUS, "night_max_sensor_gain": body.NightMaxSensorGain,
		"night_max_isp_gain": body.NightMaxISPGain,
	}
	changesPicture := false
	for name, v := range picture {
		if v == nil {
			continue
		}
		if lim := pictureLimits[name]; *v < lim[0] || *v > lim[1] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("'%s' doit être entre %d et %d", name, lim[0], lim[1]))
			return
		}
		changesPicture = true
	}
	if body.DayNight != nil {
		switch *body.DayNight {
		case camera.DayNightAuto, camera.DayNightDay, camera.DayNightNight:
		default:
			writeErr(w, http.StatusBadRequest, "'day_night' doit être auto, day ou night")
			return
		}
		changesPicture = true
	}
	if body.UpsideDown == nil && !changesPicture {
		writeErr(w, http.StatusBadRequest, "aucun réglage à changer")
		return
	}

	// Start from the current settings: hlcamd takes the picture
	// settings together, and the ones not sent keep their value.
	cfg, err := s.readCameraConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "échec lecture des réglages vidéo: "+err.Error())
		return
	}
	if body.UpsideDown != nil {
		if err := s.cam.SetUpsideDown(r.Context(), *body.UpsideDown); err != nil {
			writeErr(w, http.StatusInternalServerError, "échec rotation de l'image: "+err.Error())
			return
		}
		cfg.UpsideDown = *body.UpsideDown
		s.log.Info("image rotation set", "upside_down", cfg.UpsideDown)
	}
	if changesPicture {
		p := &cfg.Picture
		if body.DayNight != nil {
			p.DayNight = *body.DayNight
		}
		overlay(&p.Brightness, body.Brightness)
		overlay(&p.Contrast, body.Contrast)
		overlay(&p.Lightness, body.Lightness)
		overlay(&p.Saturation, body.Saturation)
		overlay(&p.NightMaxShutterUS, body.NightMaxShutterUS)
		overlay(&p.NightMaxSensorGain, body.NightMaxSensorGain)
		overlay(&p.NightMaxISPGain, body.NightMaxISPGain)
		if err := s.cam.SetPicture(r.Context(), *p); err != nil {
			writeErr(w, http.StatusInternalServerError, "échec réglage de l'image: "+err.Error())
			return
		}
		s.log.Info("image settings set", "day_night", p.DayNight, "brightness", p.Brightness, "contrast", p.Contrast,
			"lightness", p.Lightness, "saturation", p.Saturation, "night_max_shutter_us", p.NightMaxShutterUS,
			"night_max_sensor_gain", p.NightMaxSensorGain, "night_max_isp_gain", p.NightMaxISPGain)
	}
	writeJSON(w, http.StatusOK, cfg)
}

// overlay sets *dst to *v when v was sent.
func overlay(dst, v *int) {
	if v != nil {
		*dst = *v
	}
}
