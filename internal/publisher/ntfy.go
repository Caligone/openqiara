package publisher

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caligone/openqiara/internal/alarm"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

const (
	// ntfyCalm is how long a sensor must see nothing before what it sees is
	// told again: one alert while someone walks around, not one per step.
	ntfyCalm = 5 * time.Minute
	// ntfyCause is how long before the alarm goes off what was seen may be
	// its cause: the longest entry delay, and some more.
	ntfyCause = 5 * time.Minute
	// ntfyMute is how long before a sensor that falls silent is told of again:
	// a battery that dies has it come and go.
	ntfyMute = 12 * time.Hour
)

// NtfyPublisher tells phones when the alarm goes off and what the sensors see
// (internal/ntfy). It takes no command.
type NtfyPublisher struct {
	cfg  func() config.Config
	send func(ntfy.Message)
	calm time.Duration

	mu      sync.Mutex
	alarm   string // as last published, empty until then
	sensors map[int]camera.Sensor
	seen    map[sighting]span
	mute    map[int]time.Time // when a sensor last fell silent
}

// span is when a sighting last began, and when it was last going on.
type span struct {
	began, last time.Time
	told        bool // since it was last calm
}

// sighting is something a sensor can see.
type sighting struct {
	sensor int
	*sight
}

type sight struct {
	of        func(camera.Sensor) *bool
	text, tag string
	priority  int
	sudden    bool // a door that opens: each time counts, and it is over at once
}

var sights = map[string][]*sight{
	"DWS": {{of: func(s camera.Sensor) *bool { return s.Open }, text: "Vient de s'ouvrir.", tag: "door", priority: ntfy.High, sudden: true}},
	"PIR": {{of: func(s camera.Sensor) *bool { return s.Motion }, text: "Mouvement détecté.", tag: "walking", priority: ntfy.High}},
	"CAM": {
		{of: func(s camera.Sensor) *bool { return s.Human }, text: "Une personne est en vue.", tag: "bust_in_silhouette", priority: ntfy.High},
		{of: func(s camera.Sensor) *bool { return s.Pet }, text: "Un animal est en vue.", tag: "paw_prints", priority: ntfy.Normal},
	},
}

// NewNtfyPublisher returns the publisher of the phone alerts, sent with send.
// cfg is read at each event.
func NewNtfyPublisher(cfg func() config.Config, send func(ntfy.Message)) *NtfyPublisher {
	return &NtfyPublisher{cfg: cfg, send: send, calm: ntfyCalm,
		sensors: map[int]camera.Sensor{}, seen: map[sighting]span{}, mute: map[int]time.Time{}}
}

func (n *NtfyPublisher) Start(_ context.Context, sensors []camera.Sensor, _ *CommandHandler) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, s := range sensors {
		n.sensors[s.ID] = s
	}
	return nil
}

// PublishSensorState tells what s sees that it did not see before.
func (n *NtfyPublisher) PublishSensorState(_ context.Context, s camera.Sensor) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	before, known := n.sensors[s.ID]
	n.sensors[s.ID] = s
	cfg := n.cfg()
	events, now := cfg.Ntfy.EventsMode(), time.Now()
	sensorsToo := events == "armed" || events == "all"

	if sensorsToo && known && before.Reachable && !s.Reachable {
		if last, again := n.mute[s.ID]; !again || now.Sub(last) >= ntfyMute {
			text := "Ne répond plus : pile vide, ou trop loin ?"
			if s.Type == "CAM" {
				text = "Ne répond plus : débranchée, ou plus de Wi-Fi ?"
			}
			n.send(ntfy.Message{Title: ntfyName(s), Text: text, Tag: "warning", Priority: ntfy.Quiet})
		}
		n.mute[s.ID] = now
	}
	for _, what := range sights[s.Type] {
		on, was := isTrue(what.of(s)), isTrue(what.of(before))
		if !on && (!was || what.sudden) {
			continue // nothing in sight, or a door that closes
		}
		key := sighting{s.ID, what}
		seen := n.seen[key]
		if on && !was {
			if what.sudden || now.Sub(seen.last) >= n.calm {
				seen.told = false
			}
			if !seen.told && n.wanted(events, cfg, s.ID) {
				n.send(ntfy.Message{Title: ntfyName(s), Text: what.text, Tag: what.tag, Priority: what.priority})
				seen.told = true
			}
			seen.began = now
		}
		seen.last = now
		n.seen[key] = seen
	}
	return nil
}

// wanted tells whether what this sensor sees is to be told now. In doubt
// about the alarm, yes.
func (n *NtfyPublisher) wanted(events string, cfg config.Config, id int) bool {
	switch events {
	case "all":
		return true
	case "armed":
		switch n.alarm {
		case string(alarm.StateDisarmed), string(alarm.StateArming):
			return false
		case string(alarm.StateArmedNight): // the alarm ignores some sensors at night
			return !slices.ContainsFunc(cfg.Sensors, func(se config.SensorEntry) bool { return se.ID == id && se.NightAllowed })
		}
		return true
	}
	return false
}

// PublishAlarmState tells when the alarm goes off, and when it is over.
func (n *NtfyPublisher) PublishAlarmState(_ context.Context, state string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	before := n.alarm
	n.alarm = state
	if state == before || n.cfg().Ntfy.EventsMode() == "none" {
		return nil
	}
	switch {
	case state == string(alarm.StateTriggered):
		n.send(ntfy.Message{Title: "Alarme déclenchée", Text: n.cause(), Tag: "rotating_light", Priority: ntfy.Urgent})
	case before == string(alarm.StateTriggered) && state == string(alarm.StateDisarmed):
		n.send(ntfy.Message{Title: "Alarme désarmée", Text: "L'alerte est terminée.", Tag: "white_check_mark", Priority: ntfy.Normal})
	}
	return nil
}

// cause is what the sensors saw just before the alarm went off, in order.
func (n *NtfyPublisher) cause() string {
	var causes []sighting
	for key, seen := range n.seen {
		if time.Since(seen.last) < ntfyCause {
			causes = append(causes, key)
		}
	}
	if len(causes) == 0 {
		return "Cause inconnue."
	}
	slices.SortFunc(causes, func(a, b sighting) int { return n.seen[a].began.Compare(n.seen[b].began) })
	lines := make([]string, 0, len(causes))
	for _, c := range causes {
		lines = append(lines, ntfyName(n.sensors[c.sensor])+hour(n.seen[c].began)+" : "+strings.ToLower(c.text[:1])+c.text[1:])
	}
	return strings.Join(lines, "\n")
}

// hour tells when, if the camera knows: it starts in 1970, until it gets the
// time from the Internet.
func hour(t time.Time) string {
	if t.Year() < 2020 {
		return ""
	}
	return t.Format(", 15 h 04")
}

func (n *NtfyPublisher) Close() error { return nil }

func isTrue(b *bool) bool { return b != nil && *b }

// ntfyName names a sensor: without a name of its own, by the number the web
// page shows.
func ntfyName(s camera.Sensor) string {
	switch {
	case s.Label != "":
		return s.Label
	case s.Main:
		return "Caméra principale"
	}
	kind := "Capteur"
	switch s.Type {
	case "DWS":
		kind = "Détecteur d'ouverture"
	case "PIR":
		kind = "Détecteur de mouvement"
	case "SRN":
		kind = "Sirène"
	case "KPD":
		kind = "Clavier"
	case "CAM":
		kind = "Caméra"
	}
	return fmt.Sprintf("%s #%d", kind, s.ID)
}
