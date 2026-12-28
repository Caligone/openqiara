package main

import (
	"github.com/caligone/openqiara/internal/hlevents"
)

// inSight tells whether a person and whether a pet are in the camera's
// sight, out of its detections. One object is one or the other: classified
// again, a person taken for a pet no longer counts as a person.
type inSight struct {
	set     func(human, pet bool)
	classes map[string]string // object in sight → its class
}

// handle takes the detections one at a time (hlevents.Dispatcher).
func (s *inSight) handle(det hlevents.Detection) {
	if s.classes == nil {
		s.classes = map[string]string{}
	}
	if det.Present {
		s.classes[det.ObjectID] = det.Class
	} else {
		delete(s.classes, det.ObjectID)
	}
	var human, pet bool
	for _, class := range s.classes {
		human = human || class == hlevents.IVClassHuman
		pet = pet || class == hlevents.IVClassPet
	}
	s.set(human, pet)
}
