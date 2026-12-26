package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/caligone/openqiara/internal/hlevents"
)

// fakeCameraMotion counts the motions the alarm gets.
type fakeCameraMotion struct{ motions int }

func (f *fakeCameraMotion) HandleCameraMotion() { f.motions++ }

func human(id string, present bool) hlevents.Detection {
	return hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: id, Present: present, Confidence: 0.9}
}

// TestCameraAlarm: one motion per person coming into sight, none for a
// person reported again, a pet, before the engine starts, or with the
// option off; a person who left and comes back is a new motion.
func TestCameraAlarm(t *testing.T) {
	enabled := true
	c := newCameraAlarm(func() bool { return enabled }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	alarm := &fakeCameraMotion{}
	expect := func(want int) {
		t.Helper()
		if alarm.motions != want {
			t.Fatalf("motions = %d, want %d", alarm.motions, want)
		}
	}

	c.Handle(human("1", true)) // the engine not started yet
	c.SetAlarm(alarm)
	c.Handle(human("1", true)) // already in sight
	expect(0)

	c.Handle(human("2", true))
	c.Handle(human("2", true)) // a better confidence
	c.Handle(hlevents.Detection{Class: hlevents.IVClassPet, ObjectID: "3", Present: true})
	expect(1)

	c.Handle(human("2", false))
	c.Handle(human("2", true))
	expect(2)

	enabled = false
	c.Handle(human("4", true))
	expect(2)
}
