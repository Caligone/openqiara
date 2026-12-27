package discord

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"

	"github.com/caligone/openqiara/internal/notify"
)

// The buttons under an alert.
const (
	buttonDisarm = "openqiara_disarm"
	buttonPhoto  = "openqiara_photo"
)

// commands are the slash commands, as Discord shows them.
func commands() []*discordgo.ApplicationCommand {
	choice := func(name, description string, choices ...string) []*discordgo.ApplicationCommandOption {
		o := &discordgo.ApplicationCommandOption{
			Type: discordgo.ApplicationCommandOptionString, Name: name, Description: description, Required: true,
		}
		for _, c := range choices {
			o.Choices = append(o.Choices, &discordgo.ApplicationCommandOptionChoice{Name: c, Value: c})
		}
		return []*discordgo.ApplicationCommandOption{o}
	}
	return []*discordgo.ApplicationCommand{
		{Name: "etat", Description: "État de l'alarme et des capteurs"},
		{Name: "photo", Description: "Prendre une photo avec la caméra"},
		{Name: "armer", Description: "Armer l'alarme, tout de suite", Options: choice("mode", "Mode", "absence", "nuit")},
		{Name: "desarmer", Description: "Désarmer l'alarme"},
		{Name: "cache", Description: "Ouvrir ou fermer le cache de l'objectif", Options: choice("position", "Position", "ouvert", "fermé")},
		{Name: "sirene", Description: "Tester la sirène, son discret"},
	}
}

func (b *Bot) buttons() []discordgo.MessageComponent {
	row := discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{Label: "Photo", Style: discordgo.SecondaryButton, CustomID: buttonPhoto},
	}}
	if b.cfg.AllowDisarm {
		row.Components = append(row.Components,
			discordgo.Button{Label: "Désarmer", Style: discordgo.DangerButton, CustomID: buttonDisarm})
	}
	return []discordgo.MessageComponent{row}
}

// onInteraction runs a command or a button.
func (b *Bot) onInteraction(ctx context.Context, i *discordgo.Interaction) {
	var name, arg string
	switch i.Type {
	case discordgo.InteractionApplicationCommand:
		data := i.ApplicationCommandData()
		name = data.Name
		if len(data.Options) > 0 {
			arg, _ = data.Options[0].Value.(string)
		}
	case discordgo.InteractionMessageComponent:
		switch i.MessageComponentData().CustomID {
		case buttonDisarm:
			name = "desarmer"
		case buttonPhoto:
			name = "photo"
		}
	}
	if name == "" {
		return
	}

	user := i.User // in a direct message
	if i.Member != nil {
		user = i.Member.User
	}
	if user == nil {
		return
	}
	if msg := b.forbidden(i.ChannelID, user.ID, name, arg); msg != "" {
		b.log.Warn("discord: command refused", "command", name, "user", user.ID, "channel", i.ChannelID)
		_ = b.s.InteractionRespond(i, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{Content: msg, Flags: discordgo.MessageFlagsEphemeral},
		})
		return
	}

	// Answer first, act next: Discord shows a command as failed after 3 s,
	// and replays the ones missed during a short network cut. A disarm the
	// user believes failed must not go through later.
	if err := b.s.InteractionRespond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
	}); err != nil {
		b.log.Warn("discord: command expired, not run", "command", name, "error", err)
		return
	}
	b.log.Info("discord: command", "command", name, "arg", arg, "user", user.ID)

	text, photo := b.run(ctx, name, arg)
	edit := &discordgo.WebhookEdit{Content: &text, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if photo != nil {
		edit.Files = []*discordgo.File{photoFile(photo)}
	}
	if _, err := b.s.InteractionResponseEdit(i, edit); err != nil {
		b.log.Warn("discord: answer not sent", "command", name, "error", err)
	}
}

// forbidden tells why user may not run a command, "" when they may.
func (b *Bot) forbidden(channelID, userID, name, arg string) string {
	switch {
	case channelID != b.cfg.ChannelID:
		return "Cette commande ne marche que dans le salon de l'alarme."
	case !slices.Contains(b.cfg.AllowedUsers, userID):
		return "Vous n'êtes pas autorisé à piloter l'alarme. Votre identifiant Discord, à ajouter dans la page web de la caméra : `" + userID + "`"
	case b.cfg.AllowDisarm:
		return ""
	case name == "desarmer":
		return "Le désarmement depuis Discord est désactivé. Il s'active dans la page web de la caméra."
	case name == "cache" && arg != "ouvert" && b.alarmState() != "disarmed":
		// It blinds an armed camera.
		return "Alarme armée : le cache ne se ferme pas depuis Discord, sauf si le désarmement y est autorisé."
	}
	return ""
}

func (b *Bot) run(ctx context.Context, name, arg string) (text string, photo []byte) {
	switch name {
	case "etat":
		return b.report(), nil

	case "photo":
		if !b.hooks.ShutterOpen() {
			return "Le cache de l'objectif est fermé : `/cache ouvert` pour l'ouvrir.", nil
		}
		ctx, cancel := context.WithTimeout(ctx, photoTimeout)
		defer cancel()
		jpeg, err := b.hooks.Photo(ctx)
		if err != nil {
			b.log.Warn("discord: no photo", "error", err)
			return "La caméra n'a pas donné d'image. Réessayez dans quelques secondes.", nil
		}
		return "📷", jpeg

	case "armer":
		state := "armed_away"
		if arg == "nuit" {
			state = "armed_night"
		}
		b.cmds.OnAlarmCommand(state)
		return "Armement demandé (" + notify.ModeName(state) + ").", nil

	case "desarmer":
		b.cmds.OnAlarmCommand("disarmed")
		return "Désarmement demandé.", nil

	case "cache":
		b.cmds.OnShutterCommand(arg == "ouvert")
		if arg == "ouvert" {
			return "Ouverture du cache demandée.", nil
		}
		return "Fermeture du cache demandée.", nil

	case "sirene":
		if b.alarmState() != "disarmed" {
			return "Le test n'est possible qu'alarme désarmée.", nil
		}
		for _, s := range b.hooks.Sensors() {
			if s.Type != "SRN" {
				continue
			}
			if err := b.hooks.SirenTest(ctx, s.ID); err != nil {
				b.log.Warn("discord: siren test failed", "error", err)
				return "La sirène n'a pas répondu.", nil
			}
			return "🔔 Test de la sirène lancé.", nil
		}
		return "Aucune sirène appairée.", nil
	}
	return "Commande inconnue.", nil
}

// report is the answer to /etat.
func (b *Bot) report() string {
	var sb strings.Builder
	sb.WriteString(b.alarmLine())
	if b.hooks.ShutterOpen() {
		sb.WriteString("\nCache de l'objectif ouvert.")
	} else {
		sb.WriteString("\nCache de l'objectif fermé.")
	}
	for _, s := range b.hooks.Sensors() {
		state := "OK"
		switch {
		case !s.Reachable:
			state = "**ne répond plus**"
		case s.Type == "DWS" && s.Open == nil, s.Type == "PIR" && s.Motion == nil:
			state = "pas encore de nouvelles"
		case on(s.Open):
			state = "**ouvert**"
		case s.Open != nil:
			state = "fermé"
		case on(s.Motion):
			state = "**mouvement**"
		case s.Motion != nil:
			state = "calme"
		}
		if on(s.BatteryLow) {
			state += fmt.Sprintf(", batterie faible (%d %%)", s.Battery)
		}
		line := fmt.Sprintf("\n• %s : %s", notify.SensorName(s), state)
		if sb.Len()+len(line) > 1900 { // Discord stops at 2000
			sb.WriteString("\n…")
			break
		}
		sb.WriteString(line)
	}
	return sb.String()
}
