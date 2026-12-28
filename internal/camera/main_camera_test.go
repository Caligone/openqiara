package camera

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/health"
)

// TestMainCamera: the camera gets its entry once, beside a satellite one,
// says who is in sight and is not deleted.
func TestMainCamera(t *testing.T) {
	c, _, store := newRadio(t, dws, config.SensorEntry{ID: 30, Type: "CAM", Radio: config.RadioNode{Addr: 12}})
	if err := addMainCamera(store); err != nil {
		t.Fatal(err)
	}
	sensors := c.CachedSensors()
	if len(store.Get().Sensors) != 3 || len(sensors) != 3 || sensors[1].Main {
		t.Fatalf("sensors %+v, want the door, the satellite and the camera", sensors)
	}
	m := sensors[2]
	if m.ID != 31 || !m.Main || !m.Reachable || !*m.ShutterOpen || *m.Human || *m.Pet {
		t.Errorf("camera %+v", m)
	}

	c.SetInSight(true, false)
	if ev := nextEvent(t, c); ev.SensorID != 31 || !*ev.Sensor.Human || *ev.Sensor.Pet {
		t.Errorf("event %+v, want a person", ev)
	}
	c.SetInSight(true, false) // no change, no event
	c.Reload()                // keeps who is in sight
	c.SetInSight(true, true)
	if ev := nextEvent(t, c); !*ev.Sensor.Human || !*ev.Sensor.Pet {
		t.Errorf("event %+v, want a person and a pet", ev)
	}

	read := func(eco2, temp int) {
		c.SetReadings(&airquality.Air{Quality: "good", ECO2: eco2}, &health.Health{CPUTemp: temp, BootedAt: time.Unix(1798462990, 0).UTC()})
	}
	read(672, 61)
	read(672, 61) // the same, no event
	read(672, 62)
	c.SetReadings(nil, &health.Health{CPUTemp: 63}) // the air sensor did not answer
	for _, want := range []int{61, 62, 63} {
		if s := nextEvent(t, c).Sensor; s.Air == nil || s.Air.ECO2 != 672 || s.Health == nil || s.Health.CPUTemp != want || !*s.Human {
			t.Errorf("event %+v, want %d °C", s, want)
		}
	}

	if err := c.DeleteSensor(context.Background(), 31); !errors.Is(err, ErrMainCamera) || len(store.Get().Sensors) != 3 {
		t.Errorf("deleted: %v", err)
	}
	if err := c.DeleteSensor(context.Background(), 30); err != nil || len(store.Get().Sensors) != 2 {
		t.Errorf("satellite not deleted: %v", err)
	}
}
