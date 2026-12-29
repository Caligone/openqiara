package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/charmux"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/health"
	"github.com/caligone/openqiara/internal/hlevents"
	"github.com/caligone/openqiara/internal/hlsserver"
	"github.com/caligone/openqiara/internal/mediahub"
	"github.com/caligone/openqiara/internal/ota"
	"github.com/caligone/openqiara/internal/publisher"
	"github.com/caligone/openqiara/internal/recordings"
	"github.com/caligone/openqiara/internal/satellite"
	"github.com/caligone/openqiara/internal/web"
)

// satelliteMarker makes this camera a satellite of a hub camera (#96): its
// MCU runs the router firmware, paired to the hub's radio like a sensor,
// and the hub carries the alarm, the sensors and the API. boot.sh reads it
// too, to keep /data/bridge, which picks the MCU's firmware, in step.
const satelliteMarker = "/data/satellite"

func isSatellite() bool {
	_, err := os.Stat(satelliteMarker)
	return err == nil
}

// The router firmware's charmux has two channels only (RE 2026-12-27):
// 0 is the MCU's watchdog, on the
// same ports as the hub's channel 3, and 1 carries what the hub sends over
// the radio (shutter, recording, Wi-Fi), on 8007→8006. No CTRL channel: the
// router pairs to the hub by itself, Linux takes no part.
const (
	satelliteDataLocal = "127.0.0.1:8007"
	satelliteDataMCU   = "127.0.0.1:8006"
)

// runSatellite is openqiarad on a satellite: it keeps the camera up (the
// MCU's watchdog fed while hlcamd runs), serves its video, itself in HomeKit
// too, and moves its shutter when the hub asks.
func runSatellite(ctx context.Context, store *config.Store, webAddr string, logger *slog.Logger) {
	logger.Info("satellite: starting", "marker", satelliteMarker)
	if _, err := os.Stat("/data/bridge"); err == nil {
		becomeSatellite(ctx, logger)
		return
	}
	started := time.Now()

	var hub *mediahub.Hub
	resumer := camera.NewHlcamdResumer(func() time.Time { return hub.LastSample() }, 10*time.Second, 5*time.Second, logger)
	resumer.OnDead = rebootForVideo(logger)
	hub = mediahub.New("multicast 1080p + audio", mediahub.Multicast(camera.MulticastVideoMain, camera.MulticastAudio, logger), resumer, logger)

	go newMCUWatchdog(hlcamdRunning, logger).run(ctx)
	shutter := &satelliteShutter{store: store, log: logger, links: make(chan satellite.Link, 1), moved: func(ctx context.Context, open bool) {
		resumer.Shutter(ctx, open)
		if err := camera.FollowShutter(ctx, open); err != nil {
			logger.Warn("satellite: following the shutter failed", "error", err)
		}
	}}
	go shutter.run(ctx)
	motion := func(bool) {}
	if hk := store.Get().HomeKit; hk.Enabled && hk.Camera.Enabled {
		if cam := startSatelliteHomeKit(ctx, hk, hub, logger); cam != nil {
			motion = cam.SetMotion
		}
	}
	ctx, restart := context.WithCancel(ctx)
	defer restart()
	announcer := &announcer{path: satelliteMarker, store: store, log: logger, links: shutter.links,
		client: &http.Client{Timeout: 10 * time.Second}, restart: restart, erase: recordings.Card.Erase, changed: make(chan struct{}, 1)}
	_, installer := newUpdater(func() bool { return !announcer.mayReboot.Load() }, logger)
	announcer.install = func(tag string) error { return installer.Start(ctx, tag) }
	go ota.ConfirmTrial(ctx, hlcamdRunning, logger)
	go serveEventCollector(ctx, hlevents.NewDispatcher(logger, announcer.detections(motion), 30*time.Second), logger)
	go watchReadings(ctx, func(air *airquality.Air, h *health.Health) {
		if air != nil {
			announcer.air.Store(air)
		}
		announcer.health.Store(h)
	}, logger)
	go announcer.run(ctx)

	mux := http.NewServeMux()
	mux.Handle("GET /stream/", hlsserver.New(hub, true, logger))
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role":    "satellite",
			"version": BuildInfo(),
			"uptime":  int(time.Since(started).Seconds()),
		})
	})
	srv := &http.Server{Addr: webAddr, Handler: web.Guard(store, logger, mux), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: web.MaxHeaderBytes}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	logger.Info("satellite: web server starting", "addr", webAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("satellite: web server failed", "error", err)
	}
}

// startSatelliteHomeKit publishes this camera in HomeKit, as the hub does
// its own: a standalone accessory, the only kind HomeKit Secure Video
// records, with its video straight from here. nil if it failed.
func startSatelliteHomeKit(ctx context.Context, hk config.HomeKitConfig, hub *mediahub.Hub, logger *slog.Logger) *publisher.HomeKitCamera {
	pub := publisher.NewHomeKitPublisher(publisher.HomeKitConfig{
		Pin:    hk.Pin,
		Camera: publisher.CameraConfig{Enabled: true, Name: hk.Camera.Name},
	}, logger)
	if err := ownHomeKit(homeKitDir, ownMAC()); err != nil {
		logger.Warn("satellite: HomeKit identity not marked as this camera's", "error", err)
	}
	if err := pub.StartCamera(ctx); err != nil {
		logger.Error("satellite: HomeKit failed to start", "error", err)
		return nil
	}
	pub.Camera().SetMediaHub(hub)
	return pub.Camera()
}

// satelliteShutter moves this camera's privacy shutter. Only Linux can: the
// MCU closes it when it starts, and passes the hub's orders on to Linux
// rather than obey them (RE 2026-12-27). It tells the hub each time the
// shutter moves.
type satelliteShutter struct {
	store *config.Store
	log   *slog.Logger
	// moved follows the shutter: hlcamd's streams, its night mode.
	moved func(ctx context.Context, open bool)
	links chan satellite.Link // the hub's address and key, as they come
}

// shutterOrder decodes what the MCU writes on channel 1: "06 v" is the hub's
// order, repeated every 10 s until Linux answers it.
func shutterOrder(data []byte) (open, ok bool) {
	if len(data) != 2 || data[0] != 0x06 {
		return false, false
	}
	return data[1] != 0, true
}

// run puts the shutter where it was last left, then obeys the hub. The port
// is free once boot.sh's loop has stopped fbxhome, which held it.
func (s *satelliteShutter) run(ctx context.Context) {
	laddr, _ := net.ResolveUDPAddr("udp4", satelliteDataLocal)
	raddr, _ := net.ResolveUDPAddr("udp4", satelliteDataMCU)
	var conn *net.UDPConn
	for {
		var err error
		if conn, err = net.DialUDP("udp4", laddr, raddr); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	defer func() { _ = conn.Close() }()
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	s.set(ctx, conn, !s.store.Get().ShutterClosed)
	buf := make([]byte, 2048)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.Warn("satellite: reading the MCU failed", "error", err)
			time.Sleep(time.Second) // a refused port answers at once
			continue
		}
		if open, ok := shutterOrder(buf[:n]); ok {
			s.set(ctx, conn, open)
			continue
		}
		if link, err := satellite.ParseLink(buf[:n]); err == nil {
			select {
			case s.links <- link:
			default: // one waits already, the hub repeats itself
			}
			continue
		}
		s.log.Info("satellite: from the hub, not understood", "len", n)
	}
}

func (s *satelliteShutter) set(ctx context.Context, conn io.Writer, open bool) {
	b := byte(0)
	if open {
		b = 1
	}
	if _, err := conn.Write([]byte{b}); err != nil {
		s.log.Error("satellite: moving the shutter failed", "open", open, "error", err)
		return
	}
	s.log.Info("satellite: shutter moved", "open", open)
	if err := s.store.Update(func(c *config.Config) { c.ShutterClosed = !open }); err != nil {
		s.log.Warn("shutter state not saved", "error", err)
	}
	go s.moved(ctx, open) // hlcamd may take a while to answer
}

// opStopNetwork stops the MCU's network (the vendor's fbxhome starts it at
// boot, 0x05), and opLeaveNetwork, refused while it runs, makes the MCU
// forget it: address 0, its flash page wiped (RE 2026-12-27). On a hub they would drop
// every sensor: only a camera marked as a satellite ever sends them.
const (
	opStopNetwork  = 0x06
	opLeaveNetwork = 0x04
)

// becomeSatellite turns a camera that still runs as a hub into a
// satellite. The router firmware reads the network the hub firmware kept
// in the MCU's flash: a camera that ever ran as a hub, if only for the
// vendor's fbxhome to make up a network at its first boot, believes it is
// paired and never looks for a hub. The network is wiped first, then
// /data/bridge goes and the camera reboots on the router firmware. If that
// fails, the camera stays up as it is, its watchdog fed, without trying
// again: a wipe is not something to repeat every few seconds.
func becomeSatellite(ctx context.Context, logger *slog.Logger) {
	go newMCUWatchdog(hlcamdRunning, logger).run(ctx)
	if err := leaveNetwork(ctx, logger); err != nil {
		logger.Error("satellite: still on the hub firmware, remove /data/satellite or reboot to try again", "error", err)
		<-ctx.Done()
		return
	}
	dropForeignHomeKit(homeKitDir, ownMAC(), logger)
	if err := os.Remove("/data/bridge"); err != nil {
		logger.Error("satellite: removing /data/bridge failed", "error", err)
		<-ctx.Done()
		return
	}
	logger.Info("satellite: network left, rebooting on the router firmware")
	_ = exec.Command("sync").Run()
	_ = exec.Command("reboot").Run()
}

// leaveNetwork has the MCU forget its network, if it has one. Its answer to
// the command is not relied on: the address read back is.
func leaveNetwork(ctx context.Context, logger *slog.Logger) error {
	mcu := charmux.New(charmux.WithLogger(logger))
	// fbxhome holds the ports until boot.sh's loop stops it.
	for mcu.Connect(ctx) != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	defer func() { _ = mcu.Close() }()
	info, err := mcu.GetInfo(ctx)
	if err != nil {
		return fmt.Errorf("reading the MCU: %w", err)
	}
	if info.Address == 0 {
		return nil
	}
	logger.Info("satellite: leaving the hub's network", "addr", info.Address, "netid", info.NetworkID)
	// A refusal (0x96, 0x86) is not an answer SendCTRL waits for: it times
	// out. The address read back tells.
	for try := 1; try <= 3; try++ {
		for _, op := range []byte{opStopNetwork, opLeaveNetwork} {
			if _, err := mcu.SendCTRL(ctx, []byte{op}); err != nil {
				logger.Warn("satellite: no answer from the MCU", "op", fmt.Sprintf("%#02x", op), "try", try, "error", err)
			}
		}
		if info, err = mcu.GetInfo(ctx); err != nil {
			return fmt.Errorf("reading the MCU back: %w", err)
		}
		if info.Address == 0 {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("the MCU kept its network (addr %d)", info.Address)
}
