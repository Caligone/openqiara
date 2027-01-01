package web

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

// SetPhones lets the page send a test alert. Call before Start.
func (s *Server) SetPhones(p *ntfy.Sender) { s.phones = p }

// maskNtfy hides the topic and the token: with the topic alone, one reads the
// alerts and sends false ones. Sent back as they are, they are left unchanged.
func maskNtfy(n config.NtfyConfig) config.NtfyConfig {
	n.Events, n.Server = n.EventsMode(), cmp.Or(n.Server, ntfy.DefaultURL)
	if n.Topic != "" {
		n.Topic = maskedSecret
	}
	if n.Token != "" {
		n.Token = maskedSecret
	}
	return n
}

func (s *Server) handleGetNtfy(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, maskNtfy(s.store.Get().Ntfy))
}

// ntfyTopic is what ntfy takes as a topic, 16 characters at least: on a public
// server, a word anyone would think of is read by anyone.
var ntfyTopic = regexp.MustCompile(`^[-_A-Za-z0-9]{16,64}$`)

func (s *Server) handleUpdateNtfy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Events *string `json:"events"`
		Server *string `json:"server"`
		Topic  *string `json:"topic"`
		Token  *string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	was := s.store.Get().Ntfy
	n := was
	if body.Events != nil {
		switch *body.Events {
		case "none", "alarm", "armed", "all":
			n.Events = *body.Events
		default:
			writeErr(w, http.StatusBadRequest, "events invalide (none, alarm, armed ou all)")
			return
		}
	}
	if body.Server != nil {
		u, err := url.Parse(*body.Server)
		if *body.Server != "" && (err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "") {
			writeErr(w, http.StatusBadRequest, "adresse du serveur ntfy invalide (https://ntfy.sh)")
			return
		}
		n.Server = *body.Server
	}
	if body.Topic != nil && *body.Topic != maskedSecret {
		if *body.Topic != "" && !ntfyTopic.MatchString(*body.Topic) {
			writeErr(w, http.StatusBadRequest, "sujet ntfy invalide (16 à 64 lettres, chiffres, - ou _) : qui le devine lit vos alertes")
			return
		}
		n.Topic = *body.Topic
	}
	if body.Token != nil && *body.Token != maskedSecret {
		n.Token = *body.Token
	}
	// The token opens one server: never sent to another.
	if cmp.Or(n.Server, ntfy.DefaultURL) != cmp.Or(was.Server, ntfy.DefaultURL) && was.Token != "" && (body.Token == nil || *body.Token == maskedSecret) {
		writeErr(w, http.StatusBadRequest, "nouveau serveur ntfy : donner aussi son jeton, ou un jeton vide")
		return
	}
	if n.Events != "" && n.Events != "none" && n.Topic == "" {
		writeErr(w, http.StatusBadRequest, "choisir d'abord un sujet ntfy")
		return
	}
	if err := s.store.Update(func(cfg *config.Config) { cfg.Ntfy = n }); err != nil {
		writeErr(w, http.StatusInternalServerError, "échec sauvegarde: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, maskNtfy(n))
}

// handleNtfyTest sends a test alert and waits for the server's answer: what
// goes wrong is for the user to read.
func (s *Server) handleNtfyTest(w http.ResponseWriter, r *http.Request) {
	if s.phones == nil {
		writeErr(w, http.StatusServiceUnavailable, "alertes indisponibles")
		return
	}
	if s.store.Get().Ntfy.EventsMode() == "none" {
		writeErr(w, http.StatusConflict, "alertes désactivées : les activer et enregistrer d'abord")
		return
	}
	if err := s.phones.Test(r.Context(), ntfy.Message{Title: "Essai d'OpenQiara", Text: "Les alertes arrivent bien sur ce téléphone.", Tag: "bell", Priority: ntfy.Normal}); err != nil {
		writeErr(w, http.StatusBadGateway, "le serveur ntfy n'a pas pris l'alerte : "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
