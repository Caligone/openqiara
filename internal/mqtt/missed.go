package mqtt

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/caligone/openqiara/internal/camera"
)

// What Home Assistant was never told because the broker was away: a door
// opened then closed (the outbox sends the last state only), an order that
// failed. Told afterwards for a person to read, never as states or orders:
// nothing must go off for the past.

// episode is something going on, told by one message or by several in a row: a
// door says that it is open again with each battery level.
type episode struct {
	what string
	at   time.Time
	told bool // the broker heard of it, or it was counted as missed
}

// missedReport is what is left to report.
type missedReport struct {
	missed   missedThings
	report   *outMessage  // the last report, nil once the broker has it
	reported missedThings // what it says, reported again with what follows
}

// missedThing is one thing missed, told once with how often and when.
type missedThing struct {
	What  string     `json:"what"`
	Count int        `json:"count"`
	First *time.Time `json:"first,omitempty"` // unknown before the clock is set
	Last  *time.Time `json:"last,omitempty"`

	from string // two sensors may have the same name
}

// maxMissed bounds the report. There are fewer things to miss than that, a
// few per sensor.
const maxMissed = 50

type missedThings []missedThing

// clockSet tells a real time from the 1970 of a camera that just started.
func clockSet(t time.Time) bool { return t.Year() >= 2020 }

func (l *missedThings) add(from, what string, at time.Time) {
	var when *time.Time
	if clockSet(at) {
		at = at.Truncate(time.Second)
		when = &at
	}
	l.merge(missedThing{what, 1, when, when, from})
}

func (l *missedThings) merge(m missedThing) {
	for i := range *l {
		if t := &(*l)[i]; t.What == m.What && t.from == m.from {
			t.Count += m.Count
			t.First, t.Last = cmp.Or(t.First, m.First), cmp.Or(m.Last, t.Last)
			return
		}
	}
	if len(*l) < maxMissed {
		*l = append(*l, m)
	}
}

// happening names what a sensor's state tells that must not go unnoticed, ""
// for nothing: closed, still, off.
func happening(s camera.Sensor) string {
	is := func(v *bool) bool { return v != nil && *v }
	name := sensorDisplayName(s)
	switch {
	case s.Type == "DWS" && is(s.Open):
		return name + " : ouverture"
	case s.Type == "PIR" && is(s.Motion):
		return name + " : mouvement"
	case s.Type == "SRN" && s.SirenState == "alert":
		return name + " : alerte"
	case s.Type == "CAM" && is(s.Human) && is(s.Pet):
		return name + " : personne et animal vus"
	case s.Type == "CAM" && is(s.Human):
		return name + " : personne vue"
	case s.Type == "CAM" && is(s.Pet):
		return name + " : animal vu"
	}
	return ""
}

// orderNames are Alarmo's orders, as told in the report.
var orderNames = map[string]string{"ARM_AWAY": "armer (absent)", "ARM_NIGHT": "armer (nuit)", "DISARM": "désarmer"}

func (p *HAPublisher) missOrder(order string, err error) {
	if name, ok := orderNames[order]; ok {
		order = name
	}
	what := "Ordre « " + order + " » non transmis"
	if errors.Is(err, ErrNoAnswer) {
		what = "Ordre « " + order + " » resté sans réponse"
	}
	p.outMu.Lock()
	p.out.missed.add("", what, time.Now())
	p.outMu.Unlock()
}

func missedTopic(prefix string) string { return prefix + "/missed" }

// reportMissed publishes what was missed, once the broker answers again and
// the camera has the time.
func (p *HAPublisher) reportMissed() {
	now := time.Now()
	p.outMu.Lock()
	defer p.outMu.Unlock()
	if len(p.out.missed) == 0 || !clockSet(now) {
		return
	}
	// A report that the broker may not have goes with this one, which
	// replaces it.
	things := p.out.reported
	for _, m := range p.out.missed {
		things.merge(m)
	}
	slices.SortStableFunc(things, func(a, b missedThing) int {
		if a.First == nil || b.First == nil {
			return 0
		}
		return a.First.Compare(*b.First)
	})
	payload, err := json.Marshal(struct {
		At     time.Time    `json:"at"`
		Missed missedThings `json:"missed"`
	}{now.Truncate(time.Second), things})
	p.out.missed = nil
	if err != nil {
		p.log.Warn("mqtt: report of what was missed", "error", err)
		return
	}
	p.log.Info("mqtt: missed by Home Assistant during the outage", "things", len(things))
	p.out.reported, p.out.report = things, &outMessage{topic: missedTopic(p.prefix), payload: payload}
	p.out.note(p.out.report, p.client.IsConnectionOpen())
	// Sent next: runOutbox, which calls this, goes on until nothing is left.
}

// missedDiscovery is the entity that carries the report: its state is when,
// its attribute missed is what.
func missedDiscovery(prefix string) (topic string, p discoveryPayload) {
	id := cameraDeviceID() + "_missed"
	return "homeassistant/sensor/" + id + "/config", discoveryPayload{
		Name:                "Manqué pendant une coupure",
		UniqueID:            id,
		DeviceClass:         "timestamp",
		EntityCategory:      "diagnostic",
		StateTopic:          missedTopic(prefix),
		ValueTemplate:       "{{ value_json.at }}",
		JSONAttributesTopic: missedTopic(prefix),
		Device:              cameraDevice(),
	}
}
