package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync/atomic"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/health"
	"github.com/caligone/openqiara/internal/hlevents"
	"github.com/caligone/openqiara/internal/ota"
	"github.com/caligone/openqiara/internal/satellite"
)

// announcer tells the hub this satellite camera is there, and applies the
// settings it answers with. The link to the hub, received over the radio, is
// kept in the satellite marker, empty until then.
type announcer struct {
	path    string
	store   *config.Store
	log     *slog.Logger
	links   <-chan satellite.Link
	client  *http.Client
	restart func() // ends openqiarad, which boot.sh's loop starts again

	challenge string // the hub's, for the next announce

	human, pet atomic.Bool
	air        atomic.Pointer[airquality.Air]
	health     atomic.Pointer[health.Health]
	changed    chan struct{} // one of them did: announce it now

	install   func(tag string) error
	erase     func() error // the vendor app's recordings
	lastTry   time.Time
	mayReboot atomic.Bool // the hub's alarm is disarmed, as of the last announce
}

// installEvery spaces out the tries of an install that fails.
const installEvery = time.Hour

// detections tells the hub when a person or a pet comes in sight or leaves,
// and motion (HomeKit) for either.
func (a *announcer) detections(motion func(bool)) hlevents.DetectionSink {
	s := &inSight{set: func(human, pet bool) {
		if h, p := a.human.Swap(human), a.pet.Swap(pet); h != human || p != pet {
			select {
			case a.changed <- struct{}{}:
			default: // the announce to come will tell
			}
		}
		motion(human || pet)
	}}
	return s.handle
}

func (a *announcer) run(ctx context.Context) {
	link, known := a.load()
	tick := time.NewTicker(satellite.AnnounceEvery)
	defer tick.Stop()
	failing := false
	for {
		if known {
			err := a.announce(ctx, link)
			if err != nil && !failing {
				a.log.Warn("satellite: announcing itself to the hub failed", "hub", link.Hub, "error", err)
			} else if err == nil && failing {
				a.log.Info("satellite: the hub answers again", "hub", link.Hub)
			}
			failing = err != nil
			if failing {
				a.mayReboot.Store(false) // the alarm's state is not known
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-a.changed:
		case l := <-a.links:
			if known && l == link {
				continue
			}
			link, known, failing = l, true, false
			a.log.Info("satellite: linked to the hub", "hub", link.Hub)
			if err := a.save(link); err != nil {
				a.log.Warn("satellite: link not saved", "error", err)
			}
		}
	}
}

func (a *announcer) load() (satellite.Link, bool) {
	b, err := os.ReadFile(a.path)
	if err != nil {
		return satellite.Link{}, false
	}
	raw, err := hex.DecodeString(string(bytes.TrimSpace(b)))
	if err != nil {
		return satellite.Link{}, false
	}
	l, err := satellite.ParseLink(raw)
	return l, err == nil
}

// save replaces the marker in one go: without it, the camera would start as
// a hub.
func (a *announcer) save(l satellite.Link) error {
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(hex.EncodeToString(l.Marshal())+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

func (a *announcer) announce(ctx context.Context, l satellite.Link) error {
	body, err := json.Marshal(satellite.Announce{Version: BuildInfo(), ShutterOpen: !a.store.Get().ShutterClosed,
		Human: a.human.Load(), Pet: a.pet.Load(), Air: a.air.Load(), Health: a.health.Load()})
	if err != nil {
		return err
	}
	answer, err := a.exchange(ctx, l, body)
	if errors.Is(err, errChallenge) { // one of the two has restarted
		answer, err = a.exchange(ctx, l, body)
	}
	if err != nil {
		return err
	}
	var s satellite.Settings
	if err := json.Unmarshal(answer, &s); err != nil {
		return err
	}
	a.mayReboot.Store(s.MayReboot)
	a.follow(s.Release)
	if s.EraseRecordings {
		go func() { // thousands of files
			if err := a.erase(); err != nil {
				a.log.Error("satellite: old recordings not all erased", "error", err)
				return
			}
			a.log.Info("satellite: old recordings erased")
		}()
	}
	return a.apply(s, l.Key)
}

// errChallenge: the hub wants another challenge answered, now in a.challenge.
var errChallenge = errors.New("the hub refused the announce")

// exchange sends an announce and returns the answer, once sure it is the
// hub's: whoever took its address on the network gets nothing from here.
func (a *announcer) exchange(ctx context.Context, l satellite.Link, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+l.Hub.String()+satellite.AnnouncePath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	e, authorization := satellite.NewExchange(l.Key, a.challenge, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authorization)
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	a.challenge = resp.Header.Get(satellite.ChallengeHeader)
	if resp.StatusCode == http.StatusUnauthorized && a.challenge != "" {
		return nil, errChallenge
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the hub answered %s", resp.Status)
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if !e.FromHub(resp.Header.Get(satellite.ProofHeader), answer) {
		return nil, errors.New("the answer is not the hub's, or it runs v0.1.0-rc.42 or older")
	}
	return answer, nil
}

// follow installs the hub's release. Downloading it does not wait for the
// alarm to be disarmed, rebooting on it does (newUpdater).
func (a *announcer) follow(release string) {
	if a.install == nil || !ota.ShouldFollow(BuildInfo(), release) || time.Since(a.lastTry) < installEvery {
		return
	}
	a.lastTry = time.Now()
	switch err := a.install(release); {
	case errors.Is(err, ota.ErrBusy), errors.Is(err, ota.ErrAlreadyRunning):
	case err != nil:
		a.log.Warn("satellite: installing the hub's release failed", "release", release, "error", err)
	default:
		a.log.Info("satellite: installing the hub's release", "from", BuildInfo(), "to", release)
	}
}

// apply saves the hub's settings. HomeKit reads its own at start only: a
// change there restarts openqiarad.
func (a *announcer) apply(s satellite.Settings, k satellite.Key) error {
	cur := a.store.Get()
	hk := config.HomeKitConfig{Enabled: s.HomeKitEnabled, Pin: s.HomeKitPin,
		Camera: config.HomeKitCameraConfig{Enabled: s.HomeKitEnabled, Name: s.Name}}
	admin := config.AdminConfig{PasswordHash: s.AdminPasswordHash, SessionKey: k.SessionKey()}
	if cur.HomeKit == hk && cur.Admin == admin {
		return nil
	}
	if err := a.store.Update(func(c *config.Config) { c.HomeKit, c.Admin = hk, admin }); err != nil {
		return fmt.Errorf("save the hub's settings: %w", err)
	}
	a.log.Info("satellite: settings received from the hub", "name", s.Name, "homekit", s.HomeKitEnabled)
	if cur.HomeKit != hk {
		a.log.Info("satellite: restarting to apply them")
		a.restart()
	}
	return nil
}

// hubAddr is where satellite cameras reach this camera's web server: its
// Wi-Fi address, on the port of listen.
func hubAddr(listen string) (netip.AddrPort, error) {
	port := parseListenPort(listen)
	if port <= 0 || port > 0xffff {
		return netip.AddrPort{}, fmt.Errorf("no port in %q", listen)
	}
	ifi, err := net.InterfaceByName("ssv0")
	if err != nil {
		return netip.AddrPort{}, err
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return netip.AddrPort{}, err
	}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			return netip.AddrPortFrom(p.Addr(), uint16(port)), nil
		}
	}
	return netip.AddrPort{}, errors.New("no IPv4 address on ssv0")
}

// allShutters moves this camera's shutter and its satellites', for the
// alarm they follow together.
func allShutters(cam camera.Client) func(context.Context, bool) error {
	return func(ctx context.Context, open bool) error {
		errs := []error{cam.SetShutter(ctx, open)}
		for _, s := range cam.CachedSensors() {
			if s.Type == "CAM" && !s.Main {
				errs = append(errs, cam.SetSatelliteShutter(ctx, s.ID, open))
			}
		}
		return errors.Join(errs...)
	}
}
