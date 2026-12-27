package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/publisher"
)

const (
	testChannel = "111111111111111111"
	testGuild   = "222222222222222222"
	testApp     = "333333333333333333"
	alice       = "444444444444444444"
	mallory     = "555555555555555555"
)

// sent is a request the bot made to Discord's REST API.
type sent struct {
	method, path string
	body         map[string]any
	file         []byte
}

func (s sent) content() string { c, _ := s.body["content"].(string); return c }

// fakeDiscord is Discord's REST API and gateway, as far as the bot goes.
type fakeDiscord struct {
	t        *testing.T
	srv      *httptest.Server
	requests chan sent
	conns    chan *websocket.Conn

	mu        sync.Mutex
	fail      map[string][]int // path part → next statuses to answer
	closeCode int              // refuse to identify
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	f := &fakeDiscord{t: t, requests: make(chan sent, 200), conns: make(chan *websocket.Conn, 10), fail: map[string][]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDiscord) failNext(path string, codes ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[path] = codes
}

func (f *fakeDiscord) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/gw/" || r.URL.Path == "/gw" {
		f.gateway(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/gateway") {
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/gw"})
		return
	}
	req := sent{method: r.Method, path: r.URL.Path}
	kind, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind == "multipart/form-data" {
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			if p.FormName() == "payload_json" {
				_ = json.Unmarshal(b, &req.body)
			} else {
				req.file = b
			}
		}
	} else {
		_ = json.NewDecoder(r.Body).Decode(&req.body)
	}
	f.mu.Lock()
	status := 0
	for part, codes := range f.fail {
		if strings.Contains(r.URL.Path, part) && r.Method != http.MethodGet && len(codes) > 0 {
			status, f.fail[part] = codes[0], codes[1:]
		}
	}
	f.mu.Unlock()
	f.requests <- req
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"message":"no","code":10062}`)
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/commands"):
		_, _ = io.WriteString(w, `[]`)
	case strings.HasSuffix(r.URL.Path, "/callback"):
		w.WriteHeader(http.StatusNoContent)
	default:
		_, _ = io.WriteString(w, `{"id":"1","guild_id":"`+testGuild+`"}`)
	}
}

func (f *fakeDiscord) gateway(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	_ = c.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 40000}})
	if _, _, err := c.ReadMessage(); err != nil { // identify
		return
	}
	f.mu.Lock()
	code := f.closeCode
	f.mu.Unlock()
	if code != 0 {
		_ = c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, "no"))
		return
	}
	_ = c.WriteJSON(map[string]any{"op": 0, "t": "READY", "s": 1, "d": map[string]any{
		"session_id": "s", "user": map[string]any{"id": testApp}, "application": map[string]any{"id": testApp},
	}})
	f.conns <- c
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

// RoundTrip sends what the bot means for discord.com here.
func (f *fakeDiscord) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(f.srv.URL)
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(r)
}

// next returns the bot's next request whose path ends in suffix.
func (f *fakeDiscord) next(suffix string) sent {
	f.t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case r := <-f.requests:
			if strings.HasSuffix(r.path, suffix) {
				return r
			}
		case <-timeout:
			f.t.Fatalf("no request to %s", suffix)
		}
	}
}

// none checks that the bot stays silent on suffix.
func (f *fakeDiscord) none(suffix string) {
	f.t.Helper()
	timeout := time.After(150 * time.Millisecond)
	for {
		select {
		case r := <-f.requests:
			if strings.HasSuffix(r.path, suffix) {
				f.t.Fatalf("unexpected request to %s: %v", r.path, r.body)
			}
		case <-timeout:
			return
		}
	}
}

func (f *fakeDiscord) conn() *websocket.Conn {
	f.t.Helper()
	select {
	case c := <-f.conns:
		return c
	case <-time.After(5 * time.Second):
		f.t.Fatal("the bot did not connect")
		return nil
	}
}

// interact has user run a command, or press the button named customID.
func interact(t *testing.T, c *websocket.Conn, channel, user, command, arg, customID string) {
	t.Helper()
	d := map[string]any{
		"id": "9", "application_id": testApp, "token": "tok", "channel_id": channel, "guild_id": testGuild,
		"member": map[string]any{"user": map[string]any{"id": user}},
	}
	if customID != "" {
		d["type"], d["data"] = 3, map[string]any{"custom_id": customID, "component_type": 2}
	} else {
		data := map[string]any{"id": "8", "name": command, "type": 1}
		if arg != "" {
			data["options"] = []any{map[string]any{"name": "x", "type": 3, "value": arg}}
		}
		d["type"], d["data"] = 2, data
	}
	if err := c.WriteJSON(map[string]any{"op": 0, "t": "INTERACTION_CREATE", "s": 2, "d": d}); err != nil {
		t.Fatal(err)
	}
}

type rig struct {
	*Bot
	discord  *fakeDiscord
	commands chan string // what the camera was asked
	shutter  bool
	trigger  int
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

func newRig(t *testing.T, cfg config.DiscordConfig) *rig {
	t.Helper()
	cfg.Token, cfg.ChannelID, cfg.AllowedUsers = "secret", testChannel, []string{alice}
	r := &rig{discord: newFakeDiscord(t), commands: make(chan string, 10), shutter: true, trigger: 7}
	b, err := New(cfg, Hooks{
		Sensors: func() []camera.Sensor {
			return []camera.Sensor{
				{ID: 7, Type: "DWS", Label: "Porte d'entrée", Reachable: true, Open: yes()},
				{ID: 8, Type: "SRN", Reachable: true},
			}
		},
		TriggeredBy: func() int { return r.trigger },
		ShutterOpen: func() bool { return r.shutter },
		Photo: func(context.Context) ([]byte, error) {
			if !r.shutter {
				return nil, errors.New("paused")
			}
			return []byte("\xff\xd8jpeg"), nil
		},
		SirenTest: func(_ context.Context, id int) error { r.commands <- "siren"; return nil },
	}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	b.s.Client.Transport = r.discord
	b.retryMin, b.retryMax = 5*time.Millisecond, 20*time.Millisecond
	r.Bot = b
	t.Cleanup(func() { _ = b.Close() })
	return r
}

func (r *rig) start(t *testing.T) {
	t.Helper()
	if err := r.Start(context.Background(), r.hooks.Sensors(), &publisher.CommandHandler{
		OnAlarmCommand:   func(s string) { r.commands <- s },
		OnShutterCommand: func(open bool) { r.commands <- map[bool]string{true: "open", false: "close"}[open] },
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) asked(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-r.commands:
		if got != want {
			t.Errorf("camera asked %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("camera not asked %q", want)
	}
}

func (r *rig) notAsked(t *testing.T) {
	t.Helper()
	select {
	case got := <-r.commands:
		t.Fatalf("camera asked %q", got)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAlarmAlert(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{AllowDisarm: true})
	ctx := context.Background()
	_ = r.PublishAlarmState(ctx, "armed_away") // restored at start: no news
	r.start(t)
	if c := r.discord.next("/guilds/" + testGuild + "/commands"); c.method != http.MethodPut {
		t.Errorf("commands declared with %s", c.method)
	}
	if m := r.discord.next("/messages"); !strings.Contains(m.content(), "en ligne. Alarme armée (absence)") {
		t.Errorf("hello: %q", m.content())
	}

	_ = r.PublishAlarmState(ctx, "triggered")
	_ = r.PublishAlarmState(ctx, "triggered") // published twice: told once
	m := r.discord.next("/channels/" + testChannel + "/messages")
	if !strings.Contains(m.content(), "ALARME DÉCLENCHÉE** par **Porte d'entrée") || !strings.Contains(m.content(), "<@"+alice+">") {
		t.Errorf("alert: %q", m.content())
	}
	if j, _ := json.Marshal(m.body["allowed_mentions"]); !bytes.Contains(j, []byte(alice)) {
		t.Errorf("mentions: %s", j)
	}
	if j, _ := json.Marshal(m.body["components"]); !bytes.Contains(j, []byte(buttonDisarm)) || !bytes.Contains(j, []byte(buttonPhoto)) {
		t.Errorf("buttons: %s", j)
	}
	if p := r.discord.next("/messages"); string(p.file) != "\xff\xd8jpeg" {
		t.Errorf("photo: %q", p.file)
	}
	_ = r.PublishAlarmState(ctx, "disarmed")
	if m := r.discord.next("/messages"); !strings.Contains(m.content(), "désarmée") || !strings.Contains(m.content(), "<@"+alice+">") {
		t.Errorf("disarmed: %q", m.content())
	}
	// Not urgent: no mention.
	_ = r.PublishAlarmState(ctx, "armed_away")
	if m := r.discord.next("/messages"); !strings.Contains(m.content(), "armée (absence)") || strings.Contains(m.content(), "<@") {
		t.Errorf("armed: %q", m.content())
	}
	r.discord.none("/messages")
}

// A label cannot mention the whole server, nor can a missing photo hold
// the alert back.
func TestAlertWithoutPhotoNorServerMention(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{})
	r.shutter, r.trigger = false, 0
	r.start(t)
	r.discord.next("/messages") // hello
	_ = r.PublishAlarmState(context.Background(), "pending")
	m := r.discord.next("/messages")
	if !strings.Contains(m.content(), "Intrusion possible**.") {
		t.Errorf("alert: %q", m.content())
	}
	if j, _ := json.Marshal(m.body["components"]); bytes.Contains(j, []byte(buttonDisarm)) {
		t.Error("disarm button while disarming is not allowed")
	}
	if j, _ := json.Marshal(m.body["allowed_mentions"]); !bytes.Contains(j, []byte(`"parse":[]`)) && !bytes.Contains(j, []byte(`"parse":null`)) {
		t.Errorf("mentions not off: %s", j)
	}
	r.discord.none("/messages")
}

func TestCommands(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{AllowDisarm: true})
	_ = r.PublishAlarmState(context.Background(), "disarmed")
	r.start(t)
	c := r.discord.conn()
	answer := "/webhooks/" + testApp + "/tok/messages/@original"
	for _, tc := range []struct{ command, arg, button, asked, answer string }{
		{"armer", "absence", "", "armed_away", "absence"},
		{"armer", "nuit", "", "armed_night", "nuit"},
		{"desarmer", "", "", "disarmed", "Désarmement"},
		{"", "", buttonDisarm, "disarmed", "Désarmement"},
		{"cache", "ouvert", "", "open", "Ouverture"},
		{"cache", "fermé", "", "close", "Fermeture"},
		{"sirene", "", "", "siren", "Test"},
		{"etat", "", "", "", "Porte d'entrée : **ouvert**"},
	} {
		interact(t, c, testChannel, alice, tc.command, tc.arg, tc.button)
		if tc.asked != "" {
			r.asked(t, tc.asked)
		}
		if m := r.discord.next(answer); !strings.Contains(m.content(), tc.answer) {
			t.Errorf("%s %s: %q", tc.command, tc.arg, m.content())
		}
	}
	interact(t, c, testChannel, alice, "photo", "", "")
	if m := r.discord.next(answer); string(m.file) != "\xff\xd8jpeg" {
		t.Errorf("photo: %q %q", m.content(), m.file)
	}
}

func TestCommandsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{}) // AllowDisarm off
	_ = r.PublishAlarmState(context.Background(), "armed_away")
	r.start(t)
	c := r.discord.conn()
	for _, tc := range []struct{ name, channel, user, command, arg, button, answer string }{
		{"stranger", testChannel, mallory, "armer", "nuit", "", mallory},
		{"other channel", "999999999999999999", alice, "armer", "nuit", "", "salon"},
		{"disarm not allowed", testChannel, alice, "desarmer", "", "", "désactivé"},
		{"button of an old message", testChannel, alice, "", "", buttonDisarm, "désactivé"},
		{"blinding an armed camera", testChannel, alice, "cache", "fermé", "", "Alarme armée"},
	} {
		interact(t, c, tc.channel, tc.user, tc.command, tc.arg, tc.button)
		m := r.discord.next("/callback")
		data, _ := m.body["data"].(map[string]any)
		if text, _ := data["content"].(string); !strings.Contains(text, tc.answer) || data["flags"] != float64(64) {
			t.Errorf("%s: %v", tc.name, m.body)
		}
		r.notAsked(t)
	}
}

// Discord replays commands missed during a network cut, long after telling
// the user they failed.
func TestExpiredCommandNotRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{AllowDisarm: true})
	r.start(t)
	c := r.discord.conn()
	r.discord.failNext("/callback", http.StatusNotFound)
	interact(t, c, testChannel, alice, "desarmer", "", "")
	r.discord.next("/callback")
	r.notAsked(t)
}

func TestRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{})
	r.start(t)
	r.discord.next("/messages") // hello
	r.discord.failNext("/messages", 500, 500)
	_ = r.PublishAlarmState(context.Background(), "armed_away")
	_ = r.PublishAlarmState(context.Background(), "disarmed")
	_ = r.PublishAlarmState(context.Background(), "armed_night")
	var got []string
	for range 4 {
		got = append(got, strings.Split(r.discord.next("/messages").content(), " <t:")[0])
	}
	want := "🔓 Alarme désarmée.|🔓 Alarme désarmée.|🔓 Alarme désarmée.|🔒 Alarme armée (nuit)."
	// The first state is no news; the second is tried three times.
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("got %s", s)
	}
}

func TestRefusedByDiscord(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{})
	r.start(t)
	r.discord.next("/messages")
	r.discord.failNext("/messages", http.StatusForbidden)
	_ = r.PublishAlarmState(context.Background(), "triggered")
	r.discord.next("/messages")
	r.discord.none("/messages")
	if s := r.Status(); !s.Connected || !strings.Contains(s.Error, "accès") {
		t.Errorf("status %+v", s)
	}
}

func TestBadToken(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{})
	r.discord.closeCode = 4004
	r.start(t)
	deadline := time.Now().Add(5 * time.Second)
	for r.Status().Error == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s := r.Status(); s.Connected || !strings.Contains(s.Error, "jeton") {
		t.Errorf("status %+v", s)
	}
}

func TestReconnect(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{})
	r.start(t)
	_ = r.discord.conn().Close()
	interact(t, r.discord.conn(), testChannel, alice, "armer", "nuit", "")
	r.asked(t, "armed_night")
}

// The alarm engine publishes under its lock: Discord down must not hold it.
func TestPublishNeverBlocks(t *testing.T) {
	t.Parallel()
	r := newRig(t, config.DiscordConfig{Events: "all"}) // never started
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 3 * queueSize {
			_ = r.PublishAlarmState(context.Background(), []string{"disarmed", "armed_away"}[i%2])
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked")
	}
}

func TestSensorsAndPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	door := camera.Sensor{ID: 7, Type: "DWS", Label: "Porte", Reachable: true, Open: no()}
	opened, silent := door, door
	opened.Open, silent.Reachable = yes(), false
	siren := camera.Sensor{ID: 8, Type: "SRN", Reachable: true, Battery: 50, BatteryLow: no()}
	low := siren
	low.Battery, low.BatteryLow = 15, yes()

	texts := func(b *Bot) (out []string) {
		for len(b.queue) > 0 {
			n := <-b.queue
			text := n.text()
			if n.mention {
				text = "@ " + text
			}
			out = append(out, text)
		}
		return
	}
	quietBot, chatty := newRig(t, config.DiscordConfig{}), newRig(t, config.DiscordConfig{Events: "all"})
	for _, r := range []*rig{quietBot, chatty} {
		_ = r.PublishAlarmState(ctx, "disarmed")
		for _, s := range []camera.Sensor{door, siren, opened, opened, door, silent, door, low, low} {
			_ = r.PublishSensorState(ctx, s)
		}
		r.PersonSeen()
		r.PersonSeen()
	}
	if got := texts(quietBot.Bot); len(got) != 3 ||
		!strings.Contains(got[0], "ne répond plus") || !strings.Contains(got[1], "à nouveau") || !strings.Contains(got[2], "batterie faible (15 %)") ||
		got[0][0] != '@' || got[1][0] == '@' || got[2][0] != '@' {
		t.Errorf("alarm: %q", got)
	}
	if got := texts(chatty.Bot); len(got) != 6 || !strings.Contains(got[0], "ouvert") || !strings.Contains(got[1], "fermé") || !strings.Contains(got[5], "Personne") || got[0][0] == '@' || got[5][0] == '@' {
		t.Errorf("all: %q", got)
	}

	// Someone home for the night walks by the camera: no alert.
	_ = quietBot.PublishAlarmState(ctx, "armed_night")
	quietBot.PersonSeen()
	_ = quietBot.PublishAlarmState(ctx, "armed_away")
	quietBot.PersonSeen()
	quietBot.PersonSeen()
	if got := texts(quietBot.Bot); len(got) != 3 || !strings.Contains(got[2], "Personne") || got[2][0] != '@' {
		t.Errorf("people: %q", got)
	}
	// Still there a minute later: another photo, the phone stays quiet.
	quietBot.quietUntil["person"] = time.Now()
	quietBot.PersonSeen()
	if got := texts(quietBot.Bot); len(got) != 1 || got[0][0] == '@' {
		t.Errorf("person again: %q", got)
	}
}
