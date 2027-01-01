package publisher

import (
	"slices"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

// phone is what the alerts of a test leave on it.
type phone struct {
	*NtfyPublisher
	t    *testing.T
	cfg  config.Config
	sent []ntfy.Message
}

func newPhone(t *testing.T, events string, sensors ...camera.Sensor) *phone {
	t.Helper()
	p := &phone{t: t, cfg: config.Config{Ntfy: config.NtfyConfig{Events: events, Topic: "a-topic"}}}
	p.NtfyPublisher = NewNtfyPublisher(func() config.Config { return p.cfg }, func(m ntfy.Message) { p.sent = append(p.sent, m) })
	if err := p.Start(t.Context(), sensors, nil); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *phone) sensor(s camera.Sensor) {
	p.t.Helper()
	if err := p.PublishSensorState(p.t.Context(), s); err != nil {
		p.t.Fatal(err)
	}
}

func (p *phone) state(s string) {
	p.t.Helper()
	if err := p.PublishAlarmState(p.t.Context(), s); err != nil {
		p.t.Fatal(err)
	}
}

// told returns what was sent since the last call, as "title: text".
func (p *phone) told() []string {
	var out []string
	for _, m := range p.sent {
		out = append(out, m.Title+": "+m.Text)
	}
	p.sent = nil
	return out
}

func door(open bool) camera.Sensor {
	return camera.Sensor{ID: 14, Type: "DWS", Label: "Entrée", Reachable: true, Open: &open}
}

func motion(on bool) camera.Sensor {
	return camera.Sensor{ID: 26, Type: "PIR", Reachable: true, Motion: &on}
}

func cam(human, pet bool) camera.Sensor {
	return camera.Sensor{ID: 27, Type: "CAM", Main: true, Reachable: true, Human: &human, Pet: &pet}
}

const (
	doorOpens = "Entrée: Vient de s'ouvrir."
	moves     = "Détecteur de mouvement #26: Mouvement détecté."
	person    = "Caméra principale: Une personne est en vue."
	pet       = "Caméra principale: Un animal est en vue."
)

func TestNtfySensors(t *testing.T) {
	p := newPhone(t, "all", camera.Sensor{ID: 14, Type: "DWS", Reachable: true}, camera.Sensor{ID: 26, Type: "PIR", Reachable: true})
	steps := []struct {
		name string
		see  camera.Sensor
		want []string
	}{
		{"a door opens, its state unknown since the start", door(true), []string{doorOpens}},
		{"it says so again", door(true), nil},
		{"it closes", door(false), nil},
		{"it opens again at once", door(true), []string{doorOpens}},
		{"someone moves", motion(true), []string{moves}},
		{"stops", motion(false), nil},
		{"and moves again", motion(true), nil},
		{"the camera sees nobody", cam(false, false), nil},
		{"a person", cam(true, false), []string{person}},
		{"with a pet", cam(true, true), []string{pet}},
		{"both leave", cam(false, false), nil},
		{"and come back", cam(true, true), nil},
	}
	for _, s := range steps {
		p.sensor(s.see)
		if got := p.told(); !slices.Equal(got, s.want) {
			t.Errorf("%s: told %q, want %q", s.name, got, s.want)
		}
	}
}

// TestNtfyCalm: what moves for an hour is told once, until all is calm.
func TestNtfyCalm(t *testing.T) {
	p := newPhone(t, "all")
	p.calm = 400 * time.Millisecond
	for range 5 { // 100 ms in all, never calm
		p.sensor(motion(true))
		p.sensor(motion(false))
		time.Sleep(20 * time.Millisecond)
	}
	if got := p.told(); !slices.Equal(got, []string{moves}) {
		t.Errorf("while it moves: told %q", got)
	}
	time.Sleep(420 * time.Millisecond)
	p.sensor(motion(true))
	if got := p.told(); !slices.Equal(got, []string{moves}) {
		t.Errorf("after the calm: told %q", got)
	}
}

// TestNtfyOnceArmed: who leaves moves until the door is shut. What moves next,
// once the alarm is armed, is told all the same.
func TestNtfyOnceArmed(t *testing.T) {
	p := newPhone(t, "armed")
	for _, state := range []string{"disarmed", "arming"} {
		p.state(state)
		p.sensor(motion(true))
		p.sensor(motion(false))
	}
	if got := p.told(); got != nil {
		t.Errorf("while one leaves: told %q", got)
	}
	p.state("armed_away")
	for range 2 {
		p.sensor(motion(true))
		p.sensor(motion(false))
	}
	if got := p.told(); !slices.Equal(got, []string{moves}) {
		t.Errorf("once armed: told %q, want %q", got, moves)
	}
}

// TestNtfyEvents: which events are told, by setting and by alarm state.
func TestNtfyEvents(t *testing.T) {
	for _, tc := range []struct {
		events, alarm string
		want          []string
	}{
		{"none", "armed_away", nil},
		{"", "armed_away", nil},
		{"alarm", "armed_away", nil},
		{"armed", "disarmed", nil},
		{"armed", "arming", nil}, // one is leaving
		{"armed", "armed_away", []string{doorOpens, moves}},
		{"armed", "armed_night", []string{doorOpens}}, // the PIR is ignored at night
		{"armed", "armed_home", []string{doorOpens, moves}},
		{"armed", "pending", []string{doorOpens, moves}},
		{"armed", "", []string{doorOpens, moves}}, // Alarmo not heard of yet: in doubt, tell
		{"all", "disarmed", []string{doorOpens, moves}},
		{"all", "armed_night", []string{doorOpens, moves}},
	} {
		p := newPhone(t, tc.events)
		p.cfg.Sensors = []config.SensorEntry{{ID: 14}, {ID: 26, NightAllowed: true}}
		p.state(tc.alarm)
		p.sensor(door(true))
		p.sensor(motion(true))
		if got := p.told(); !slices.Equal(got, tc.want) {
			t.Errorf("events %q, alarm %q: told %q, want %q", tc.events, tc.alarm, got, tc.want)
		}
	}
}

// TestNtfyAlarm: the alarm is told in every mode but off, with its cause, once.
func TestNtfyAlarm(t *testing.T) {
	for _, events := range []string{"alarm", "armed", "all"} {
		p := newPhone(t, events)
		p.state("disarmed")
		p.state("armed_away")
		p.sensor(door(true))
		p.state("pending")
		p.sensor(motion(true))
		p.told()
		p.state("triggered")
		p.state("triggered")
		hour := time.Now().Format("15 h 04")
		if len(p.sent) != 1 || p.sent[0].Priority != ntfy.Urgent {
			t.Fatalf("%s: sent %+v, want one urgent message", events, p.sent)
		}
		if want := "Entrée, " + hour + " : vient de s'ouvrir.\nDétecteur de mouvement #26, " + hour + " : mouvement détecté."; p.sent[0].Text != want && time.Now().Format("15 h 04") == hour {
			t.Errorf("%s: cause %q, want %q", events, p.sent[0].Text, want)
		}
		p.told()
		p.state("disarmed")
		if got := p.told(); !slices.Equal(got, []string{"Alarme désarmée: L'alerte est terminée."}) {
			t.Errorf("%s: once over, told %q", events, got)
		}
	}
	p := newPhone(t, "alarm") // after a restart
	p.state("triggered")
	if got := p.told(); !slices.Equal(got, []string{"Alarme déclenchée: Cause inconnue."}) {
		t.Errorf("restarted while it rings: told %q", got)
	}
	p = newPhone(t, "none")
	p.state("triggered")
	if got := p.told(); got != nil {
		t.Errorf("off: told %q", got)
	}
}

func TestHour(t *testing.T) {
	if got := hour(time.Date(2027, 1, 1, 14, 5, 0, 0, time.UTC)); got != ", 14 h 05" {
		t.Errorf("hour = %q", got)
	}
	if got := hour(time.Date(1970, 1, 12, 14, 5, 0, 0, time.UTC)); got != "" {
		t.Errorf("before the camera has the time: %q, want none", got)
	}
}

// TestNtfyUnreachable: a sensor that falls silent is told once in a while, its
// dying battery has it come and go. Only if what the sensors see is told too.
func TestNtfyUnreachable(t *testing.T) {
	siren := func(reachable bool) camera.Sensor {
		return camera.Sensor{ID: 23, Type: "SRN", Reachable: reachable}
	}
	silent := []string{"Sirène #23: Ne répond plus : pile vide, ou trop loin ?"}
	lately := newPhone(t, "alarm", siren(true))
	lately.sensor(siren(false))
	lately.sensor(siren(true))
	lately.cfg.Ntfy.Events = "all"
	lately.sensor(siren(false))
	if got := lately.told(); !slices.Equal(got, silent) {
		t.Errorf("asked for since the last time: told %q, want %q", got, silent)
	}
	for events, want := range map[string][]string{"none": nil, "alarm": nil, "armed": silent, "all": silent} {
		p := newPhone(t, events, siren(true))
		for range 3 {
			p.sensor(siren(false))
			p.sensor(siren(true))
		}
		if got := p.told(); !slices.Equal(got, want) {
			t.Errorf("%s: told %q, want %q", events, got, want)
		}
	}
}
