package camera

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/radio"
	"github.com/caligone/openqiara/internal/satellite"
)

// announced is a satellite camera heard over HTTP.
type announced struct {
	host    string
	version string
	at      time.Time
}

// linkSatellites sends its link to every satellite camera that does not
// announce itself: just paired, or the hub's address changed. It also drops
// the address of those gone quiet. Called with mu held.
func (c *RadioClient) linkSatellites(now time.Time) {
	if c.pairing != nil && !isClosed(c.pairing.done) {
		return // the MCU is on the pairing channel
	}
	for _, id := range slices.Sorted(maps.Keys(c.nodes)) {
		n := c.nodes[id]
		if n.Model != radio.CAM {
			continue
		}
		if a, ok := c.announced[id]; ok {
			if now.Sub(a.at) <= satellite.AnnounceTimeout {
				continue
			}
			delete(c.announced, id)
			c.log.Warn("satellite: no longer announces itself", "id", id, "host", a.host)
			s := c.sensors[id]
			s.Host, s.Version = "", ""
			setBool(&s.Human, false) // or it would stay in sight for good
			setBool(&s.Pet, false)
			s.Air, s.Health = nil, nil
			c.sensors[id] = s
			c.emit(s)
		}
		if c.HubAddr == nil {
			continue
		}
		hub, err := c.HubAddr()
		if err != nil {
			c.log.Warn("satellite: no address to give it", "id", id, "error", err)
			continue
		}
		key, err := c.satelliteKey(id)
		if err != nil {
			c.log.Error("satellite: no key for it", "id", id, "error", err)
			continue
		}
		c.log.Info("satellite: sending it the hub's address", "id", id, "hub", hub)
		_ = c.send(c.engine.SatelliteData(n.Addr, satellite.Link{Hub: hub, Key: key}.Marshal()))
	}
}

// satelliteKey returns a satellite's key, drawn the first time.
func (c *RadioClient) satelliteKey(id int) (key satellite.Key, err error) {
	for _, se := range c.store.Get().Sensors {
		if b, err := hex.DecodeString(se.SatelliteKey); se.ID == id && err == nil && len(b) == len(key) {
			return satellite.Key(b), nil
		}
	}
	_, _ = rand.Read(key[:]) // never fails (crypto/rand)
	return key, c.store.Update(func(cfg *config.Config) {
		if i := slices.IndexFunc(cfg.Sensors, func(se config.SensorEntry) bool { return se.ID == id }); i >= 0 {
			cfg.Sensors[i].SatelliteKey = key.String()
		}
	})
}

// AnnounceSatellite records a satellite camera that announced itself from
// host. ok is false when no paired camera has that key.
func (c *RadioClient) AnnounceSatellite(key, host string, a satellite.Announce) (id int, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, se := range c.store.Get().Sensors {
		if se.Type == "CAM" && se.SatelliteKey != "" && subtle.ConstantTimeCompare([]byte(se.SatelliteKey), []byte(key)) == 1 {
			id, ok = se.ID, true
		}
	}
	s, known := c.sensors[id]
	if !ok || !known {
		return 0, false
	}
	now := time.Now()
	before := s
	c.announced[id] = announced{host: host, version: a.Version, at: now}
	c.heard[id] = now
	s.LastSeen = now.Unix()
	s.Reachable, s.Host, s.Version = true, host, a.Version
	changed := setBool(&s.ShutterOpen, a.ShutterOpen)
	changed = setBool(&s.Human, a.Human) || changed
	changed = setBool(&s.Pet, a.Pet) || changed
	changed = setReading(&s.Air, a.Air) || changed
	changed = setReading(&s.Health, a.Health) || changed
	c.sensors[id] = s
	if changed || s.Host != before.Host || s.Version != before.Version || !before.Reachable {
		if s.Host != before.Host || s.Version != before.Version {
			c.log.Info("satellite: announced itself", "id", id, "host", host, "version", a.Version)
		}
		c.emit(s)
	}
	return id, true
}

// setBool points p at v; false when it held v already, its pointer kept.
func setBool(p **bool, v bool) bool {
	if *p != nil && **p == v {
		return false
	}
	*p = &v
	return true
}

// setReading does it for a reading; nil, none yet, changes nothing.
func setReading[T comparable](p **T, v *T) bool {
	if v == nil || *p != nil && **p == *v {
		return false
	}
	*p = v
	return true
}

// SetSatelliteShutter asks a satellite camera to move its privacy shutter,
// over the radio: it needs no network. The camera reports it once moved
// (Sensor.ShutterOpen). The main camera's id moves its own.
func (c *RadioClient) SetSatelliteShutter(ctx context.Context, id int, open bool) error {
	if id != 0 && id == c.mainCamera() {
		return c.SetShutter(ctx, open)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.nodes[id]
	if !ok || n.Model != radio.CAM {
		return fmt.Errorf("radio: %w: %d", ErrNotSatellite, id)
	}
	return c.send(c.engine.SatelliteShutter(n.Addr, open))
}

// ErrNotSatellite: no satellite camera has that id.
var ErrNotSatellite = errors.New("no such satellite camera")
