// Package discord is the camera's Discord bot: it sends the alarm's alerts
// to one channel and takes commands from it.
//
// The bot connects out to Discord, over the gateway's websocket: nothing on
// the camera is reachable from the internet. Discord is an extra, never
// needed: without a network the alarm, the siren and the other publishers
// work as ever, and the alerts wait.
//
// The commands act on an alarm, so they are narrow by default: only from the
// configured channel, only from the users listed in the config, and turning
// the alarm off needs a setting of its own.
package discord

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/gorilla/websocket"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/publisher"
)

const (
	// queueSize bounds the messages waiting for Discord.
	queueSize = 64
	// staleAfter is when a message that is not an alarm's is not worth
	// sending any more.
	staleAfter = 2 * time.Minute
	// alarmStaleAfter is the same for an alarm's: a day without a network.
	alarmStaleAfter = 24 * time.Hour
	// quiet is how long a person, or a motion sensor, stays silent once
	// told: one walking by is seen many times.
	quiet = time.Minute
	// photoTimeout: hlcamd sends a JPEG a second, unless it is paused.
	photoTimeout = 5 * time.Second
)

// Hooks is what the bot needs of the camera. Every one is required. They
// are called from the bot's own goroutines, never from a Publish call.
type Hooks struct {
	Sensors func() []camera.Sensor
	// TriggeredBy is the sensor that set the alarm off, 0 when not known.
	TriggeredBy func() int
	ShutterOpen func() bool
	Photo       func(ctx context.Context) ([]byte, error) // a JPEG
	SirenTest   func(ctx context.Context, sensorID int) error
}

// Status is the bot's connection, for the web page.
type Status struct {
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
}

// Bot is the Discord bot. It implements publisher.Publisher.
type Bot struct {
	cfg   config.DiscordConfig
	hooks Hooks
	log   *slog.Logger
	s     *discordgo.Session
	cmds  *publisher.CommandHandler

	// Backoff between two tries.
	retryMin, retryMax time.Duration

	queue        chan note
	disconnected chan struct{}
	stop         context.CancelFunc
	hello        sync.Once

	mu         sync.Mutex
	status     Status
	alarm      string
	sensors    map[int]camera.Sensor // as last published
	quietUntil map[string]time.Time
}

var _ publisher.Publisher = (*Bot)(nil)

// note is a message to send.
type note struct {
	at      time.Time
	alarm   bool // kept through a long network cut
	text    func() string
	mention bool
	buttons bool
	photo   <-chan []byte // the picture, sent after the text; nil for none
}

// New builds the bot; Start connects it. The camera has no CA certificates
// of its own: roots is the bundle to check Discord's with.
func New(cfg config.DiscordConfig, hooks Hooks, roots *x509.CertPool, logger *slog.Logger) (*Bot, error) {
	s, err := discordgo.New("Bot " + cfg.Token)
	if err != nil {
		return nil, fmt.Errorf("discord: %w", err)
	}
	tlsConfig := &tls.Config{RootCAs: roots}
	s.Client = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsConfig, IdleConnTimeout: time.Minute,
	}}
	s.Dialer = &websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 20 * time.Second, TLSClientConfig: tlsConfig}
	s.StateEnabled = false           // no cache of the server: memory is short
	s.ShouldReconnectOnError = false // keepConnected does, without its 10 min waits
	s.Identify.Intents = discordgo.IntentsNone
	return &Bot{
		cfg: cfg, hooks: hooks, log: logger, s: s,
		retryMin: 2 * time.Second, retryMax: time.Minute,
		queue:        make(chan note, queueSize),
		disconnected: make(chan struct{}, 1),
		sensors:      map[int]camera.Sensor{},
		quietUntil:   map[string]time.Time{},
	}, nil
}

// Start connects to Discord in the background, and keeps trying. States
// published before it are kept.
func (b *Bot) Start(ctx context.Context, sensors []camera.Sensor, cmds *publisher.CommandHandler) error {
	ctx, b.stop = context.WithCancel(ctx)
	b.cmds = cmds
	b.mu.Lock()
	for _, s := range sensors {
		if _, ok := b.sensors[s.ID]; !ok {
			b.sensors[s.ID] = s
		}
	}
	b.mu.Unlock()

	b.s.AddHandler(func(*discordgo.Session, *discordgo.Disconnect) {
		b.setConnected(false)
		select {
		case b.disconnected <- struct{}{}:
		default:
		}
	})
	b.s.AddHandler(func(_ *discordgo.Session, r *discordgo.Ready) { b.onReady(ctx, r) })
	b.s.AddHandler(func(_ *discordgo.Session, i *discordgo.InteractionCreate) { b.onInteraction(ctx, i.Interaction) })
	go b.keepConnected(ctx)
	go b.send(ctx)
	return nil
}

// Close disconnects the bot.
func (b *Bot) Close() error {
	if b.stop == nil {
		return nil
	}
	b.stop()
	return b.s.Close()
}

// Status tells how the bot does.
func (b *Bot) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *Bot) setConnected(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status.Connected = on
}

// setError records what the user has to fix; "" once it works.
func (b *Bot) setError(msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status.Error = msg
}

func (b *Bot) keepConnected(ctx context.Context) {
	wait := b.retryMin
	for ctx.Err() == nil {
		opened := time.Now()
		select { // of an earlier connection
		case <-b.disconnected:
		default:
		}
		err := b.s.Open()
		var closed *websocket.CloseError
		if errors.As(err, &closed) && closed.Code == 4004 { // authentication failed
			b.setError("jeton refusé par Discord")
			b.log.Error("discord: token refused, giving up")
			return
		}
		if err == nil || errors.Is(err, discordgo.ErrWSAlreadyOpen) {
			b.setConnected(true)
			b.log.Info("discord: connected")
			select {
			case <-b.disconnected:
				b.log.Warn("discord: disconnected")
			case <-ctx.Done():
				return
			}
			// Not for one Discord drops at once: it counts the connections.
			if time.Since(opened) > b.retryMax {
				wait = b.retryMin
			}
		} else {
			b.log.Warn("discord: cannot connect", "error", err, "retry_in", wait)
		}
		if !sleep(ctx, wait) {
			return
		}
		wait = min(2*wait, b.retryMax)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// onReady declares the commands, and says hello once: a power cut or a
// crash shows in the channel.
func (b *Bot) onReady(ctx context.Context, r *discordgo.Ready) {
	appID := r.User.ID
	if r.Application != nil && r.Application.ID != "" {
		appID = r.Application.ID
	}
	for wait := b.retryMin; ; wait = min(2*wait, b.retryMax) {
		err := b.declareCommands(appID)
		if err == nil {
			b.setError("")
			break
		}
		b.setError(explain(err))
		b.log.Error("discord: commands not declared", "error", err)
		if refused(err) {
			break
		}
		if !sleep(ctx, wait) {
			return
		}
	}
	b.hello.Do(func() {
		b.enqueue(note{text: func() string {
			return "🟢 OpenQiara est en ligne. " + b.alarmLine()
		}})
	})
}

// declareCommands declares the commands on the channel's server.
func (b *Bot) declareCommands(appID string) error {
	ch, err := b.s.Channel(b.cfg.ChannelID)
	if err != nil {
		return err
	}
	_, err = b.s.ApplicationCommandBulkOverwrite(appID, ch.GuildID, commands())
	return err
}

// PublishAlarmState tells the alarm's changes. It is called under the alarm
// engine's lock: it only queues.
func (b *Bot) PublishAlarmState(_ context.Context, state string) error {
	b.mu.Lock()
	prev := b.alarm
	b.alarm = state
	b.mu.Unlock()
	// The first state is the one restored at start, or retained by Alarmo's
	// broker: news only if the alarm is going off.
	if state == prev || prev == "" && state != "pending" && state != "triggered" {
		return nil
	}
	switch {
	case state == "triggered":
		b.enqueue(note{alarm: true, mention: true, buttons: true, photo: b.takePhoto(), text: func() string {
			return "🚨 **ALARME DÉCLENCHÉE**" + b.triggeredBy()
		}})
	case state == "pending":
		b.enqueue(note{alarm: true, buttons: true, photo: b.takePhoto(), text: func() string {
			return "⚠️ **Intrusion possible**" + b.triggeredBy() + " La sirène va sonner si l'alarme n'est pas désarmée."
		}})
	case state == "disarmed":
		b.enqueue(note{alarm: true, text: func() string { return "🔓 Alarme désarmée." }})
	case strings.HasPrefix(state, "armed_"):
		b.enqueue(note{alarm: true, text: func() string { return "🔒 Alarme armée (" + modeName(state) + ")." }})
	}
	return nil
}

// PublishSensorState tells a siren's low battery and a silent sensor, and
// with events "all" the doors and the motions too.
func (b *Bot) PublishSensorState(_ context.Context, s camera.Sensor) error {
	b.mu.Lock()
	old, known := b.sensors[s.ID]
	b.sensors[s.ID] = s
	b.mu.Unlock()
	if !known {
		return nil
	}
	say := func(text string) { b.enqueue(note{text: func() string { return text }}) }
	name := sensorName(s)
	if on(s.BatteryLow) && !on(old.BatteryLow) {
		say(fmt.Sprintf("🪫 **%s** : batterie faible (%d %%).", name, s.Battery))
	}
	if old.Reachable != s.Reachable {
		if s.Reachable {
			say(fmt.Sprintf("📶 **%s** répond à nouveau.", name))
		} else {
			say(fmt.Sprintf("📵 **%s** ne répond plus.", name))
		}
	}
	if b.cfg.EventsMode() != "all" {
		return nil
	}
	switch {
	case on(s.Open) && !on(old.Open):
		say(fmt.Sprintf("🚪 **%s** : ouvert.", name))
	case s.Open != nil && !*s.Open && on(old.Open):
		say(fmt.Sprintf("🚪 **%s** : fermé.", name))
	case on(s.Motion) && !on(old.Motion) && b.once(fmt.Sprint("motion", s.ID)):
		say(fmt.Sprintf("🏃 **%s** : mouvement.", name))
	}
	return nil
}

// PersonSeen tells that the camera sees someone: while nobody should be
// there, or always with events "all".
func (b *Bot) PersonSeen() {
	b.mu.Lock()
	state := b.alarm
	b.mu.Unlock()
	away := state == "armed_away" || state == "armed_vacation" || state == "pending" || state == "triggered"
	if !away && b.cfg.EventsMode() != "all" || !b.once("person") {
		return
	}
	b.enqueue(note{alarm: away, buttons: away, photo: b.takePhoto(), text: func() string {
		return "👤 **Personne détectée** par la caméra."
	}})
}

// once tells whether key may speak, then keeps it quiet for a while.
func (b *Bot) once(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Now().Before(b.quietUntil[key]) {
		return false
	}
	b.quietUntil[key] = time.Now().Add(quiet)
	return true
}

// takePhoto takes a picture now, whenever its message goes. The channel
// closes without one when the camera is paused.
func (b *Bot) takePhoto() <-chan []byte {
	ch := make(chan []byte, 1)
	go func() {
		defer close(ch)
		ctx, cancel := context.WithTimeout(context.Background(), photoTimeout)
		defer cancel()
		jpeg, err := b.hooks.Photo(ctx)
		if err != nil {
			b.log.Debug("discord: no photo", "error", err)
			return
		}
		ch <- jpeg
	}()
	return ch
}

// enqueue never blocks: the alarm must not wait for Discord.
func (b *Bot) enqueue(n note) {
	n.at = time.Now()
	select {
	case b.queue <- n:
	default:
		b.log.Warn("discord: too many messages waiting, one dropped")
	}
}

// send sends the queued messages in order.
func (b *Bot) send(ctx context.Context) {
	for {
		select {
		case n := <-b.queue:
			msg := &discordgo.MessageSend{
				// The time it happened, in the reader's own time zone.
				Content:         fmt.Sprintf("%s <t:%d:T>", n.text(), n.at.Unix()),
				AllowedMentions: &discordgo.MessageAllowedMentions{},
			}
			if n.mention {
				for _, id := range b.cfg.AllowedUsers {
					msg.Content += " <@" + id + ">"
				}
				msg.AllowedMentions.Users = b.cfg.AllowedUsers
			}
			if n.buttons {
				msg.Components = b.buttons()
			}
			if !b.deliver(ctx, n, func() *discordgo.MessageSend { return msg }) || n.photo == nil {
				continue
			}
			// After the text, which must not wait for it.
			if jpeg, ok := <-n.photo; ok {
				b.deliver(ctx, n, func() *discordgo.MessageSend {
					return &discordgo.MessageSend{Files: []*discordgo.File{photoFile(jpeg)}}
				})
			}
		case <-ctx.Done():
			return
		}
	}
}

// deliver sends a message, again and again while the network or Discord is
// down and the message still matters.
func (b *Bot) deliver(ctx context.Context, n note, msg func() *discordgo.MessageSend) bool {
	limit := staleAfter
	if n.alarm {
		limit = alarmStaleAfter
	}
	for wait := b.retryMin; ; wait = min(2*wait, b.retryMax) {
		_, err := b.s.ChannelMessageSendComplex(b.cfg.ChannelID, msg(), discordgo.WithContext(ctx))
		if err == nil {
			return true
		}
		if refused(err) {
			b.setError(explain(err))
			b.log.Error("discord: message refused", "error", err)
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		if time.Since(n.at) > limit {
			b.log.Warn("discord: message too old, dropped", "error", err)
			return false
		}
		b.log.Warn("discord: message not sent", "error", err, "retry_in", wait)
		if !sleep(ctx, wait) {
			return false
		}
	}
}

// refused: trying again would not help.
func refused(err error) bool {
	var rest *discordgo.RESTError
	if !errors.As(err, &rest) {
		return false
	}
	code := rest.Response.StatusCode
	return code >= 400 && code < 500 && code != http.StatusTooManyRequests && code != http.StatusRequestTimeout
}

// explain says what to fix, for the web page.
func explain(err error) string {
	var rest *discordgo.RESTError
	if errors.As(err, &rest) {
		switch rest.Response.StatusCode {
		case http.StatusUnauthorized:
			return "jeton refusé par Discord"
		case http.StatusForbidden:
			return "le bot n'a pas accès au salon, ou il lui manque une permission"
		case http.StatusNotFound:
			return "salon introuvable"
		}
		return "Discord répond " + rest.Response.Status
	}
	return "Discord injoignable"
}

func photoFile(jpeg []byte) *discordgo.File {
	return &discordgo.File{Name: "camera.jpg", ContentType: "image/jpeg", Reader: bytes.NewReader(jpeg)}
}

func on(v *bool) bool { return v != nil && *v }

// triggeredBy names the sensor that set the alarm off.
func (b *Bot) triggeredBy() string {
	id := b.hooks.TriggeredBy()
	i := slices.IndexFunc(b.hooks.Sensors(), func(s camera.Sensor) bool { return s.ID == id })
	if id == 0 || i < 0 {
		return "."
	}
	return " par **" + sensorName(b.hooks.Sensors()[i]) + "**."
}

func (b *Bot) alarmState() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.alarm
}

func (b *Bot) alarmLine() string {
	switch state := b.alarmState(); state {
	case "":
		return "État de l'alarme inconnu."
	case "disarmed":
		return "Alarme désarmée."
	case "arming":
		return "Alarme en cours d'armement."
	case "pending":
		return "Intrusion possible, délai d'entrée en cours."
	case "triggered":
		return "**Alarme déclenchée.**"
	default:
		return "Alarme armée (" + modeName(state) + ")."
	}
}

// modeName names an armed state, Alarmo's own ones included.
func modeName(state string) string {
	switch state {
	case "armed_away":
		return "absence"
	case "armed_night":
		return "nuit"
	case "armed_home":
		return "présence"
	case "armed_vacation":
		return "vacances"
	}
	return strings.TrimPrefix(state, "armed_")
}

func sensorName(s camera.Sensor) string {
	if s.Label != "" {
		return s.Label
	}
	kind := map[string]string{
		"DWS": "Détecteur d'ouverture", "PIR": "Détecteur de mouvement",
		"SRN": "Sirène", "KPD": "Clavier", "CAM": "Caméra",
	}[s.Type]
	if kind == "" {
		kind = s.Type
	}
	return fmt.Sprintf("%s %d", kind, s.ID)
}
