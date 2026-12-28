package mqtt

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/health"
)

// TestSatellitePublishState: a satellite paired since the start gets its
// entities with its first state, once.
func TestSatellitePublishState(t *testing.T) {
	c := &recordingClient{}
	p := &HAPublisher{synchronous: true, client: c, prefix: "openqiara", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	open, human := true, false
	s := camera.Sensor{ID: 30, Type: "CAM", Reachable: true, ShutterOpen: &open, Human: &human}
	for range 2 {
		if err := p.PublishState(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	var configs int
	for _, m := range c.published {
		if strings.HasSuffix(m.topic, "/config") {
			configs++
		}
	}
	last := c.published[len(c.published)-1]
	if configs != 11 || last.topic != "openqiara/sensor/30/state" || !last.retain ||
		last.payload != `{"shutter":"open","human":false,"reachable":true}` {
		t.Errorf("%d configs, last %+v", configs, last)
	}
}

// TestMainCameraPublishesReadings: the main camera has its own entities,
// its sensor adds what it reads, once per reading.
func TestMainCameraPublishesReadings(t *testing.T) {
	c := &recordingClient{}
	p := &HAPublisher{synchronous: true, client: c, prefix: "openqiara", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s := camera.Sensor{ID: 31, Type: "CAM", Main: true, Reachable: true}
	publish := func() {
		t.Helper()
		if err := errors.Join(p.PublishDiscovery(context.Background(), s), p.PublishState(context.Background(), s)); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	if len(c.published) != 0 {
		t.Errorf("published without a reading: %+v", c.published)
	}
	s.Air, s.Health = &airquality.Air{Quality: "good", ECO2: 672, TVOC: 183}, &health.Health{CPUTemp: 61}
	publish()
	publish() // someone came in sight: same reading
	if len(c.published) != 1 || c.published[0].topic != "openqiara/camera/state" || !c.published[0].retain ||
		c.published[0].payload != `{"air":{"quality":"good","eco2":672,"tvoc":183},"health":{"cpu_temp":61}}` {
		t.Errorf("published %+v", c.published)
	}
}

func TestSatelliteShutterCommand(t *testing.T) {
	for _, tc := range []struct {
		topic, payload string
		id             int
		open, ok       bool
	}{
		{"openqiara/camera/30/shutter/set", "open", 30, true, true},
		{"openqiara/camera/30/shutter/set", "closed", 30, false, true},
		{"openqiara/camera/30/shutter/set", "?", 0, false, false},
		{"openqiara/camera/x/shutter/set", "open", 0, false, false},
		{"other/camera/30/shutter/set", "open", 0, false, false},
	} {
		if id, open, ok := satelliteShutterCommand("openqiara", tc.topic, tc.payload); id != tc.id || open != tc.open || ok != tc.ok {
			t.Errorf("%s %s: %d %v %v", tc.topic, tc.payload, id, open, ok)
		}
	}
}
