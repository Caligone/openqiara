package mqtt

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/camera"
)

// TestSatellitePublishState: a satellite paired since the start gets its
// entities with its first state, once.
func TestSatellitePublishState(t *testing.T) {
	c := &recordingClient{}
	p := &HAPublisher{client: c, prefix: "openqiara", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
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
	if configs != 3 || last.topic != "openqiara/sensor/30/state" || !last.retain ||
		last.payload != `{"shutter":"open","human":false,"reachable":true}` {
		t.Errorf("%d configs, last %+v", configs, last)
	}
}

// TestMainCameraPublishesNothing: the main camera has its own entities, its
// sensor adds none.
func TestMainCameraPublishesNothing(t *testing.T) {
	c := &recordingClient{}
	p := &HAPublisher{client: c, prefix: "openqiara", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s := camera.Sensor{ID: 31, Type: "CAM", Main: true, Reachable: true}
	if err := errors.Join(p.PublishDiscovery(context.Background(), s), p.PublishState(context.Background(), s)); err != nil {
		t.Fatal(err)
	}
	if extras := BuildExtraDiscoveryTopics("openqiara", s); len(c.published)+len(extras) != 0 {
		t.Errorf("published %+v, extras %+v", c.published, extras)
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
