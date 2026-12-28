package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/caligone/openqiara/internal/alarm"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
)

// TestCamSight: a camera sets the alarm off when someone it detects comes in
// sight, once, and never on its other reports.
func TestCamSight(t *testing.T) {
	cam := func(id int, human, pet, open bool) camera.Sensor {
		return camera.Sensor{ID: id, Type: "CAM", Human: &human, Pet: &pet, ShutterOpen: &open}
	}
	people, both := []string{"human"}, []string{"human", "pet"}
	c := camSight{}
	for i, st := range []struct {
		sensor camera.Sensor
		detect []string
		want   bool
	}{
		{camera.Sensor{ID: 30, Type: "CAM"}, people, false}, // not known yet
		{cam(30, false, true, true), people, false},
		{cam(30, true, true, true), people, true},
		{cam(30, true, false, true), people, false}, // the pet left
		{cam(30, true, false, false), people, false},
		{cam(30, true, true, false), both, true}, // a pet, this time detected
		{cam(31, true, false, true), people, true},
		{cam(30, false, false, true), people, false},
		{cam(30, true, false, true), nil, false}, // detects nothing
		{cam(30, false, false, true), people, false},
		{cam(30, true, false, true), people, true}, // back again
	} {
		if got := c.entered(st.sensor, st.detect); got != st.want {
			t.Errorf("step %d: %v, want %v", i, got, st.want)
		}
	}
}

type eventsOnly struct {
	camera.Client
	events chan camera.SensorEvent
}

func (e eventsOnly) Events() <-chan camera.SensorEvent { return e.events }

type noSiren struct{}

func (noSiren) Present() bool { return false }
func (noSiren) Arm(_, _ bool) {}
func (noSiren) Disarm()       {}
func (noSiren) EntryDelay()   {}
func (noSiren) Alert()        {}

// TestCameraSetsAlarmOff: from the camera's event to the standalone alarm,
// in the modes the camera watches (#120).
func TestCameraSetsAlarmOff(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name, arm string
		entry     config.SensorEntry
		want      alarm.State
	}{
		{"nothing detected", "arm_away", config.SensorEntry{}, alarm.StateArmedAway},
		{"a person", "arm_away", config.SensorEntry{Detect: []string{"human"}}, alarm.StatePending},
		{"at night", "arm_night", config.SensorEntry{Detect: []string{"human"}}, alarm.StatePending},
		{"not at night", "arm_night", config.SensorEntry{Detect: []string{"human"}, NightAllowed: true}, alarm.StateArmedNight},
		{"at once", "arm_away", config.SensorEntry{Detect: []string{"human"}, Instant: true}, alarm.StateTriggered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.entry.ID, tc.entry.Type = 31, "CAM"
			store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
			if err := store.Update(func(c *config.Config) { c.Sensors = []config.SensorEntry{tc.entry} }); err != nil {
				t.Fatal(err)
			}
			log := slog.New(slog.DiscardHandler)
			engine := alarm.New(filepath.Join(t.TempDir(), "alarm.json"), noSiren{}, func(int) alarm.SensorConfig {
				return alarm.SensorConfig{NightAllowed: tc.entry.NightAllowed, Instant: tc.entry.Instant}
			}, nil, log)
			defer engine.Close()
			engine.HandleCommand(tc.arm, alarm.SourceRemote)

			cam := eventsOnly{events: make(chan camera.SensorEvent, 1)}
			cam.events <- camera.SensorEvent{SensorID: 31, Sensor: camera.Sensor{ID: 31, Type: "CAM", Main: true, Human: &yes}}
			close(cam.events)
			forwardEvents(context.Background(), cam, nil, nil, engine, store, nil, nil, log)
			snap := engine.Snapshot()
			if off := tc.want == alarm.StatePending || tc.want == alarm.StateTriggered; snap.State != tc.want || off != (snap.TriggeredBy == 31) {
				t.Errorf("%+v, want %s", snap, tc.want)
			}
		})
	}
}

// TestModeChangeKeepsWatching: Alarmo chosen on the web page while the
// standalone alarm is armed, the house stays watched until the reboot.
func TestModeChangeKeepsWatching(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	log := slog.New(slog.DiscardHandler)
	engine := alarm.New(filepath.Join(t.TempDir(), "alarm.json"), noSiren{}, func(int) alarm.SensorConfig {
		return alarm.SensorConfig{Instant: true}
	}, nil, log)
	defer engine.Close()
	engine.HandleCommand("arm_away", alarm.SourceRemote)
	if err := store.Update(func(c *config.Config) { c.Alarm.Mode = "alarmo" }); err != nil {
		t.Fatal(err)
	}

	open := true
	cam := eventsOnly{events: make(chan camera.SensorEvent, 1)}
	cam.events <- camera.SensorEvent{SensorID: 5, Sensor: camera.Sensor{ID: 5, Type: "DWS", Open: &open}}
	close(cam.events)
	forwardEvents(context.Background(), cam, nil, nil, engine, store, nil, nil, log)
	if got := engine.Snapshot().State; got != alarm.StateTriggered {
		t.Errorf("a door opened: %s, want %s", got, alarm.StateTriggered)
	}
}
