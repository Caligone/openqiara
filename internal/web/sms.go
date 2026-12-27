package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/freesms"
)

// freeUser is a Free Mobile login: 8 digits today.
var freeUser = regexp.MustCompile(`^\d{6,12}$`)

// smsSender is what the web page needs of the SMS alerts (*freesms.Sender).
type smsSender interface {
	SetConfig(cfg config.SMSConfig)
	Test(ctx context.Context) error
	Error() string
}

// SetSMS plugs the SMS alerts in.
func (s *Server) SetSMS(sms smsSender) { s.sms = sms }

// smsPayload is the config without its key, and why the last SMS failed.
func (s *Server) smsPayload() map[string]any {
	cfg := s.store.Get().SMS
	pass := ""
	if cfg.Pass != "" {
		pass = maskedSecret
	}
	p := map[string]any{"enabled": cfg.Enabled, "user": cfg.User, "pass": pass, "events": cfg.EventsMode()}
	if s.sms != nil && s.sms.Error() != "" {
		p["error"] = s.sms.Error()
	}
	return p
}

func (s *Server) handleGetSMS(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.smsPayload())
}

// handleUpdateSMS writes the fields given, the others stay. It applies at
// once.
func (s *Server) handleUpdateSMS(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool   `json:"enabled"`
		User    *string `json:"user"`
		Pass    *string `json:"pass"`
		Events  *string `json:"events"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	next := s.store.Get().SMS
	if body.Enabled != nil {
		next.Enabled = *body.Enabled
	}
	if body.User != nil {
		next.User = strings.TrimSpace(*body.User)
	}
	if body.Pass != nil && *body.Pass != "" && *body.Pass != maskedSecret {
		next.Pass = strings.TrimSpace(*body.Pass)
	}
	if body.Events != nil {
		next.Events = *body.Events
	}
	if msg := checkSMS(next); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if err := s.store.Update(func(cfg *config.Config) { cfg.SMS = next }); err != nil {
		writeErr(w, http.StatusInternalServerError, "échec sauvegarde config: "+err.Error())
		return
	}
	if s.sms != nil {
		s.sms.SetConfig(next)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// checkSMS tells what is wrong with a config, "" for nothing.
func checkSMS(c config.SMSConfig) string {
	switch {
	case c.User != "" && !freeUser.MatchString(c.User):
		return "identifiant Free Mobile invalide : des chiffres attendus, pas un numéro de téléphone ni un e-mail"
	case strings.ContainsAny(c.Pass, " \t\r\n"):
		return "clé Free Mobile invalide : espaces non autorisés"
	case c.Events != "" && c.Events != "urgent" && c.Events != "all":
		return "events invalide (urgent, all)"
	case c.Enabled && (c.User == "" || c.Pass == ""):
		return "SMS : identifiant et clé Free Mobile requis"
	}
	return ""
}

// handleSMSTest sends an SMS with the saved settings, enabled or not, and
// answers once Free took it.
func (s *Server) handleSMSTest(w http.ResponseWriter, r *http.Request) {
	if s.sms == nil {
		writeErr(w, http.StatusServiceUnavailable, "SMS non disponibles")
		return
	}
	switch err := s.sms.Test(r.Context()); {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case errors.Is(err, freesms.ErrMissing):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusBadGateway, err.Error())
	}
}
