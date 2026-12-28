package mqtt

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
)

// told lists what the reports say, with how often.
func told(t *testing.T, reports []string) (things []string) {
	t.Helper()
	for _, r := range reports {
		var report struct {
			At     time.Time    `json:"at"`
			Missed missedThings `json:"missed"`
		}
		if err := json.Unmarshal([]byte(r), &report); err != nil || report.At.IsZero() {
			t.Fatalf("report %s: %v", r, err)
		}
		for _, m := range report.Missed {
			if m.First == nil || m.Last == nil || m.Last.Before(*m.First) {
				t.Errorf("%+v: no dates", m)
			}
			things = append(things, m.What+" ×"+strconv.Itoa(m.Count))
		}
	}
	return things
}

// What came and went during an outage is told once the broker is back, and
// only then: the door left open is a state, Home Assistant gets it.
func TestMissedDuringOutageIsReported(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	ctx := context.Background()
	report := missedTopic("openqiara")
	door := camera.Sensor{ID: 2, Type: "DWS", Label: "Porte"}
	window := camera.Sensor{ID: 3, Type: "DWS", Label: "Fenêtre"}
	set := func(s camera.Sensor, open bool) { s.Open = &open; _ = p.PublishState(ctx, s) }

	// Connected: seen by Home Assistant, nothing to tell.
	set(door, true)
	set(door, false)
	waitFor(t, "states sent", func() bool { return len(b.on(stateTopic("openqiara", 2))) == 2 })

	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	set(door, false)
	set(door, true)
	set(door, true) // the sensor says it again
	set(door, false)
	set(door, true)
	set(door, false)
	set(window, true) // still open at the end
	_ = p.PublishIVDetection(ctx, "human", true, 0.9, "1")
	_ = p.PublishIVDetection(ctx, "human", false, 0, "1")
	if err := p.PublishCommand(ctx, orderTopic, []byte("ARM_AWAY")); !errors.Is(err, errNotConnected) {
		t.Fatal(err)
	}
	comeBack(t, b, p)

	want := []string{"Porte : ouverture ×2", "Caméra : personne vue ×1", "Ordre « armer (absent) » non transmis ×1"}
	if got := told(t, b.on(report)); !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
	if got := b.on(stateTopic("openqiara", 2)); len(got) != 3 {
		t.Errorf("the door's past is told as states: %q", got)
	}

	// An outage without anything to tell says nothing more.
	before := b.on(report)
	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	comeBack(t, b, p)
	if after := b.on(report); after[len(after)-1] != before[len(before)-1] {
		t.Errorf("new report %q", after)
	}
}

// States that waited on a connection that died are missed too.
func TestMissedOnADeadConnection(t *testing.T) {
	p, c := waiting()
	yes, no := true, false
	for _, open := range []*bool{&yes, &no} {
		_ = p.PublishState(context.Background(), camera.Sensor{ID: 2, Type: "DWS", Label: "Porte", Open: open})
	}
	c.closed = true
	p.resendAll()
	if m := p.out.missed; len(m) != 1 || m[0].What != "Porte : ouverture" {
		t.Errorf("missed %+v", m)
	}
}

// notes tells a door's states to the outbox of p, one after the other.
func doorSays(p *HAPublisher, states ...bool) {
	for _, open := range states {
		_ = p.PublishState(context.Background(), camera.Sensor{ID: 2, Type: "DWS", Label: "Porte", Open: &open})
	}
}

func sendAll(p *HAPublisher) {
	for p.sendNext() == nil {
	}
}

// A door that Home Assistant saw open is not missed because the sensor says
// it again, or because the state was to be sent again, when the broker goes.
func TestKnownOpeningIsNotMissed(t *testing.T) {
	for name, again := range map[string]func(p *HAPublisher){
		"said again":   func(p *HAPublisher) { doorSays(p, true) },
		"to be resent": func(p *HAPublisher) { p.resendAll() },
	} {
		p, c := waiting()
		doorSays(p, true)
		sendAll(p)
		c.closed = true
		again(p)
		doorSays(p, false)
		p.resendAll()
		if len(p.out.missed) != 0 {
			t.Errorf("%s: missed %+v", name, p.out.missed)
		}
		doorSays(p, true, false) // this one is
		if m := p.out.missed; len(m) != 1 || m[0].Count != 1 {
			t.Errorf("%s: missed %+v, want one opening", name, m)
		}
	}
}

// An opening on its way when the connection dies counts once.
func TestMissedOnceWhenItFails(t *testing.T) {
	p, c := waiting()
	doorSays(p, true)
	c.refused = stateTopic("openqiara", 2)
	p.prefix = "openqiara"
	doorSays(p, true, false)
	_ = p.sendNext()
	p.resendAll()
	total := 0
	for _, m := range p.out.missed {
		total += m.Count
	}
	if total > 1 {
		t.Errorf("missed %+v, want one opening at most", p.out.missed)
	}
}

// A report the broker did not get is not lost: the next one says it too.
func TestReportNotLost(t *testing.T) {
	p, c := waiting()
	c.closed = true
	doorSays(p, true, false)
	p.missOrder("DISARM", errNotConnected)
	c.closed = false
	p.reportMissed()
	c.closed = true // gone again before it left
	doorSays(p, true, false)
	c.closed = false
	p.reportMissed()
	sendAll(p)
	var reports []string
	for _, m := range c.published {
		if m.topic == missedTopic(p.prefix) {
			reports = append(reports, m.payload)
		}
	}
	reports = reports[len(reports)-1:]
	if got, want := told(t, reports), []string{"Porte : ouverture ×2", "Ordre « désarmer » non transmis ×1"}; !slices.Equal(got, want) {
		t.Errorf("last report %q, want %q", got, want)
	}
	if p.out.report != nil || len(p.out.reported) != 0 {
		t.Error("the report is still to be said once the broker has it")
	}
}

func TestMissedThings(t *testing.T) {
	var l missedThings
	l.add("", "a", time.Unix(60, 0)) // the clock is not set
	l.add("", "a", time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC))
	if len(l) != 1 || l[0].Count != 2 || l[0].First == nil || l[0].First.Year() != 2026 {
		t.Errorf("%+v", l)
	}
	for i := range 2 * maxMissed {
		l.add("", strconv.Itoa(i), time.Now())
	}
	if len(l) != maxMissed {
		t.Errorf("%d things, want %d at most", len(l), maxMissed)
	}
}

func TestDiscoverySnapshot_Missed(t *testing.T) {
	_, p := missedDiscovery("openqiara")
	snapshotTest(t, "discovery_missed", p)
}
