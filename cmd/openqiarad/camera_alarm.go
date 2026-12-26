package main

import (
	"log/slog"
	"sync"

	"github.com/caligone/openqiara/internal/hlevents"
)

// cameraMotion is the standalone alarm as cameraAlarm feeds it
// (alarm.Engine).
type cameraMotion interface {
	HandleCameraMotion()
}

// cameraAlarm sets the standalone alarm off on a person coming into the
// camera's sight (#120), if alarm.camera_triggers asks for it: the engine
// takes it as a motion from alarm.CameraSensorID, watched in the modes
// alarmConfigFor gives it. Each person is one motion, however many times
// the IV reports them (a better confidence) until they leave. Pets are
// left out.
//
// The detections come from the event collector's goroutines, before the
// engine starts too (SetAlarm).
type cameraAlarm struct {
	enabled func() bool // standalone and camera_triggers not none, read at each person
	log     *slog.Logger

	mu      sync.Mutex
	inSight map[string]bool // the people in sight, by IV object
	alarm   cameraMotion    // nil until the engine starts, and in alarmo mode
}

func newCameraAlarm(enabled func() bool, logger *slog.Logger) *cameraAlarm {
	return &cameraAlarm{enabled: enabled, log: logger, inSight: map[string]bool{}}
}

// SetAlarm gives the engine to feed.
func (c *cameraAlarm) SetAlarm(a cameraMotion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.alarm = a
}

// Handle follows one IV detection.
func (c *cameraAlarm) Handle(det hlevents.Detection) {
	if det.Class != hlevents.IVClassHuman {
		return
	}
	c.mu.Lock()
	arrived := det.Present && !c.inSight[det.ObjectID]
	if det.Present {
		c.inSight[det.ObjectID] = true
	} else {
		delete(c.inSight, det.ObjectID)
	}
	a := c.alarm
	c.mu.Unlock()
	if !arrived || a == nil || !c.enabled() {
		return
	}
	c.log.Info("alarm: person seen by the camera", "object", det.ObjectID, "confidence", det.Confidence)
	a.HandleCameraMotion()
}
