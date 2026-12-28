package camera

import (
	"errors"
	"slices"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/health"
)

// ErrMainCamera: the camera openqiarad runs on cannot be deleted.
var ErrMainCamera = errors.New("the main camera cannot be deleted")

// addMainCamera gives the camera openqiarad runs on its entry among the
// sensors, at the first start: what it sees can set the alarm off (#120),
// as with a satellite camera.
func addMainCamera(store *config.Store) error {
	if slices.ContainsFunc(store.Get().Sensors, config.SensorEntry.MainCamera) {
		return nil
	}
	return store.Update(func(cfg *config.Config) {
		cfg.Sensors = append(cfg.Sensors, config.SensorEntry{ID: nextID(*cfg), Type: "CAM"})
	})
}

// mainCamera returns the main camera's sensor id, 0 without one.
func (c *RadioClient) mainCamera() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, s := range c.sensors {
		if s.Main {
			return id
		}
	}
	return 0
}

// SetInSight takes who the main camera sees, as satellite cameras announce
// it for theirs.
func (c *RadioClient) SetInSight(human, pet bool) {
	c.updateMain(func(s *Sensor) bool {
		changed := setBool(&s.Human, human)
		return setBool(&s.Pet, pet) || changed
	})
}

// SetReadings takes what the main camera reads of its air and of itself.
func (c *RadioClient) SetReadings(air *airquality.Air, h *health.Health) {
	c.updateMain(func(s *Sensor) bool {
		changed := setReading(&s.Air, air)
		return setReading(&s.Health, h) || changed
	})
}

// updateMain changes the main camera's sensor, and tells when it did.
func (c *RadioClient) updateMain(change func(*Sensor) bool) {
	id := c.mainCamera()
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.sensors[id]
	if !ok || !change(&s) {
		return
	}
	c.sensors[id] = s
	c.emit(s)
}
