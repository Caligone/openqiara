package camera

import (
	"context"
	"errors"
	"testing"

	"github.com/caligone/openqiara/internal/config"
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

	if err := c.DeleteSensor(context.Background(), 31); !errors.Is(err, ErrMainCamera) || len(store.Get().Sensors) != 3 {
		t.Errorf("deleted: %v", err)
	}
	if err := c.DeleteSensor(context.Background(), 30); err != nil || len(store.Get().Sensors) != 2 {
		t.Errorf("satellite not deleted: %v", err)
	}
}
