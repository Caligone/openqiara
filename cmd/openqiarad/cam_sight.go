package main

import (
	"slices"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
)

// camSight is who each camera saw last, by sensor id.
type camSight map[int]struct{ human, pet bool }

// entered tells whether someone the camera sets the alarm off for (detect:
// "human", "pet") just came in its sight. Its other reports, a shutter that
// moves or a pet that leaves, are no new motion while a person stays there.
func (c camSight) entered(s camera.Sensor, detect []string) bool {
	last := c[s.ID]
	now := last
	now.human, now.pet = s.Human != nil && *s.Human, s.Pet != nil && *s.Pet
	c[s.ID] = now
	return now.human && !last.human && slices.Contains(detect, "human") ||
		now.pet && !last.pet && slices.Contains(detect, "pet")
}

func detectOf(cfg config.Config, id int) []string {
	for _, se := range cfg.Sensors {
		if se.ID == id {
			return se.Detect
		}
	}
	return nil
}
