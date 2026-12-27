package web

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/discord"
)

// discordID is a Discord id, a "snowflake".
var discordID = regexp.MustCompile(`^\d{17,20}$`)

// maxDiscordUsers bounds the mentions of an alert (2000 characters).
const maxDiscordUsers = 20

// SetDiscordStatus tells how the bot does; without it, it is not running.
func (s *Server) SetDiscordStatus(fn func() discord.Status) {
	s.discordStatus = fn
}

// discordPayload is the bot's config without its token, and its state.
func (s *Server) discordPayload() map[string]any {
	cfg := s.store.Get().Discord
	token := ""
	if cfg.Token != "" {
		token = maskedSecret
	}
	users := cfg.AllowedUsers
	if users == nil {
		users = []string{}
	}
	p := map[string]any{
		"enabled":       cfg.Enabled,
		"token":         token,
		"channel_id":    cfg.ChannelID,
		"allowed_users": users,
		"allow_disarm":  cfg.AllowDisarm,
		"events":        cfg.EventsMode(),
	}
	if s.discordStatus != nil {
		p["status"] = s.discordStatus()
	}
	return p
}

func (s *Server) handleGetDiscord(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.discordPayload())
}

// handleUpdateDiscord writes the fields given, the others stay.
func (s *Server) handleUpdateDiscord(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled      *bool     `json:"enabled"`
		Token        *string   `json:"token"`
		ChannelID    *string   `json:"channel_id"`
		AllowedUsers *[]string `json:"allowed_users"`
		AllowDisarm  *bool     `json:"allow_disarm"`
		Events       *string   `json:"events"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	next := s.store.Get().Discord
	if body.Enabled != nil {
		next.Enabled = *body.Enabled
	}
	if body.Token != nil && *body.Token != "" && *body.Token != maskedSecret {
		next.Token = strings.TrimSpace(*body.Token)
	}
	if body.ChannelID != nil {
		next.ChannelID = strings.TrimSpace(*body.ChannelID)
	}
	if body.AllowedUsers != nil {
		next.AllowedUsers = *body.AllowedUsers
	}
	if body.AllowDisarm != nil {
		next.AllowDisarm = *body.AllowDisarm
	}
	if body.Events != nil {
		next.Events = *body.Events
	}
	if msg := checkDiscord(next); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if err := s.store.Update(func(cfg *config.Config) { cfg.Discord = next }); err != nil {
		writeErr(w, http.StatusInternalServerError, "échec sauvegarde config: "+err.Error())
		return
	}
	// Read only at boot, as the MQTT broker is.
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reboot_required": true})
}

// checkDiscord tells what is wrong with a config, "" for nothing.
func checkDiscord(d config.DiscordConfig) string {
	switch {
	case strings.ContainsAny(d.Token, " \t\r\n"):
		return "jeton Discord invalide : espaces non autorisés"
	case d.ChannelID != "" && !discordID.MatchString(d.ChannelID):
		return "identifiant de salon Discord invalide : 17 à 20 chiffres attendus"
	case len(d.AllowedUsers) > maxDiscordUsers:
		return "20 utilisateurs Discord au plus"
	case slices.ContainsFunc(d.AllowedUsers, func(id string) bool { return !discordID.MatchString(id) }):
		return "identifiant d'utilisateur Discord invalide : 17 à 20 chiffres attendus, pas un pseudo"
	case d.Events != "" && d.Events != "alarm" && d.Events != "all":
		return "events invalide (alarm, all)"
	case d.Enabled && (d.Token == "" || d.ChannelID == ""):
		return "Discord : jeton du bot et identifiant du salon requis"
	}
	return ""
}
