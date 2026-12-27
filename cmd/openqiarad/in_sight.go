package main

import (
	"sync"

	"github.com/caligone/openqiara/internal/hlevents"
)

// inSight drives the camera's HomeKit motion sensor (HomeKit Secure Video's
// trigger): on while anyone, person or pet, is in sight.
type inSight struct {
	set func(bool)

	mu  sync.Mutex
	ids map[string]bool
}

func (s *inSight) handle(det hlevents.Detection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[string]bool{}
	}
	if det.Present {
		s.ids[det.ObjectID] = true
	} else {
		delete(s.ids, det.ObjectID)
	}
	// Under the lock: detections come on their own goroutines, and a late
	// set(true) would leave the sensor stuck.
	s.set(len(s.ids) > 0)
}
