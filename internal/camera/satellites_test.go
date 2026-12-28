package camera

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

// TestSatelliteLink: a satellite gets its link until it announces itself with
// that key, and again once it is quiet.
func TestSatelliteLink(t *testing.T) {
	c, mcu, store := newRadio(t, config.SensorEntry{ID: 30, Type: "CAM", Radio: config.RadioNode{Addr: 12}})
	hub := netip.MustParseAddrPort("192.0.2.1:80")
	link := func(now time.Time) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.HubAddr = func() (netip.AddrPort, error) { return hub, nil }
		c.linkSatellites(now)
	}
	link(time.Now())
	f := mcu.sent(t)
	l, err := satellite.ParseLink(f.Payload)
	if err != nil || l.Hub != hub || f.GWDst != 12 || f.Route != 12 || f.WFlags != 0x08 {
		t.Fatalf("link %+v %v in %+v", l, err, f)
	}
	if got := store.Get().Sensors[0].SatelliteKey; got != l.Key.String() {
		t.Errorf("key saved %q, sent %q", got, l.Key)
	}
	if _, ok := c.AnnounceSatellite("", "192.0.2.2", satellite.Announce{}); ok {
		t.Error("announced without a key")
	}
	id, ok := c.AnnounceSatellite(l.Key.String(), "192.0.2.2", satellite.Announce{Version: "v1", ShutterOpen: true, Human: true, Air: &airquality.Air{Quality: "good", ECO2: 672}})
	if s := nextEvent(t, c).Sensor; !ok || id != 30 || s.Host != "192.0.2.2" || s.Version != "v1" || s.ShutterOpen == nil || !*s.ShutterOpen || s.Human == nil || !*s.Human || s.Air == nil || s.Air.ECO2 != 672 {
		t.Errorf("announced: %d %v %+v", id, ok, s)
	}
	link(time.Now())
	mcu.quiet(t)
	link(time.Now().Add(time.Hour))
	if again, err := satellite.ParseLink(mcu.sent(t).Payload); err != nil || again != l {
		t.Errorf("link again %+v %v, want %+v", again, err, l)
	}
	if s := nextEvent(t, c).Sensor; s.Host != "" || s.Air != nil || s.Human == nil || *s.Human {
		t.Errorf("host kept once quiet: %+v", s)
	}
}

func TestSatelliteShutter(t *testing.T) {
	c, mcu, _ := newRadio(t, dws, config.SensorEntry{ID: 30, Type: "CAM", Radio: config.RadioNode{Addr: 12}})
	if err := c.SetSatelliteShutter(context.Background(), dws.ID, true); !errors.Is(err, ErrNotSatellite) {
		t.Errorf("a door sensor's shutter: %v", err)
	}
	if err := c.SetSatelliteShutter(context.Background(), 30, true); err != nil {
		t.Fatal(err)
	}
	if f := mcu.sent(t); f.GWDst != 12 || f.Route != 12 || f.Flags != 0x0d43 || f.WFlags != 0x02 || string(f.Payload) != "\x01" {
		t.Errorf("order %+v", f)
	}
	r := fromSensor(12, 5, 0x02, 1)
	r.Flags = 0x01c2
	mcu.rx(r)
	if s := nextEvent(t, c).Sensor; s.ShutterOpen == nil || !*s.ShutterOpen {
		t.Errorf("reported %+v", s)
	}
}
