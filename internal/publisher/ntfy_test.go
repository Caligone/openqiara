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

// TestNtfyAlarm: the alarm is told once, with what the sensors saw.
func TestNtfyAlarm(t *testing.T) {
	p := newPhone(t, "alarm")
	p.state("disarmed")
	p.state("armed_away")
	p.sensor(door(true))
	p.state("pending")
	p.sensor(motion(true))
	if got := p.told(); got != nil {
		t.Errorf("before the alarm goes off: told %q", got)
	}
	p.state("triggered")
	p.state("triggered")
	hour := time.Now().Format("15 h 04")
	if len(p.sent) != 1 || p.sent[0].Priority != ntfy.Urgent {
		t.Fatalf("sent %+v, want one urgent message", p.sent)
	}
	if want := "Entrée, " + hour + " : vient de s'ouvrir.\nDétecteur de mouvement #26, " + hour + " : mouvement détecté."; p.sent[0].Text != want && time.Now().Format("15 h 04") == hour {
		t.Errorf("cause %q, want %q", p.sent[0].Text, want)
	}
	p.told()
	p.state("disarmed")
	if got := p.told(); !slices.Equal(got, []string{"Alarme désarmée: L'alerte est terminée."}) {
		t.Errorf("once over, told %q", got)
	}

	p = newPhone(t, "alarm") // after a restart
	p.state("triggered")
	if got := p.told(); !slices.Equal(got, []string{"Alarme déclenchée: Cause inconnue."}) {
		t.Errorf("restarted while it rings: told %q", got)
	}
	for _, events := range []string{"none", ""} {
		p = newPhone(t, events)
		p.state("triggered")
		if got := p.told(); got != nil {
			t.Errorf("off: told %q", got)
		}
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
