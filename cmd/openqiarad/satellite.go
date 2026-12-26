package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/charmux"
	"github.com/caligone/openqiara/internal/hlsserver"
	"github.com/caligone/openqiara/internal/mediahub"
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

// The router firmware's charmux has two channels only (RE 2026-12-27,
// re_reports/20261227/slave_pairing.md): 0 is the MCU's watchdog, on the
// same ports as the hub's channel 3, and 1 carries what the hub sends over
// the radio (shutter, recording, Wi-Fi), on 8007→8006. No CTRL channel: the
// router pairs to the hub by itself, Linux takes no part.
const (
	satelliteDataLocal = "127.0.0.1:8007"
	satelliteDataMCU   = "127.0.0.1:8006"
)

// runSatellite is openqiarad on a satellite: it keeps the camera up (the
// MCU's watchdog fed while hlcamd runs), serves its video, and logs what
// the hub sends over the radio. The rest (announcing itself to the hub,
// obeying its orders) comes next.
func runSatellite(ctx context.Context, webAddr string, logger *slog.Logger) {
	logger.Info("satellite: starting", "marker", satelliteMarker)
	if _, err := os.Stat("/data/bridge"); err == nil {
		becomeSatellite(ctx, logger)
		return
	}
	started := time.Now()

	var hub *mediahub.Hub
	resumer := camera.NewHlcamdResumer(func() time.Time { return hub.LastSample() }, 10*time.Second, 5*time.Second, logger)
	hub = mediahub.New("multicast 1080p + audio", mediahub.Multicast(camera.MulticastVideoMain, camera.MulticastAudio, logger), resumer, logger)
	go func() {
		select {
		case <-time.After(10 * time.Second): // hlcamd registers on fbxbus
			resumer.Shutter(ctx, true)
		case <-ctx.Done():
		}
	}()

	go newMCUWatchdog(hlcamdRunning, logger).run(ctx)
	go logHubData(ctx, logger)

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
	srv := &http.Server{Addr: webAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	logger.Info("satellite: web server starting", "addr", webAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("satellite: web server failed", "error", err)
	}
}

// logHubData logs every datagram of channel 1: what the hub sends, before
// openqiarad knows what to do with it. A few bytes now and then, never the
// radio's own traffic. The port is free once boot.sh's loop has stopped
// fbxhome, which held it.
func logHubData(ctx context.Context, logger *slog.Logger) {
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
	logger.Info("satellite: listening to the hub", "local", satelliteDataLocal)
	buf := make([]byte, 2048)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Warn("satellite: reading the hub failed", "error", err)
			time.Sleep(time.Second) // a refused port answers at once
			continue
		}
		logger.Info("satellite: from the hub", "data", hex.EncodeToString(buf[:n]))
	}
}

// opStopNetwork stops the MCU's network (the vendor's fbxhome starts it at
// boot, 0x05), and opLeaveNetwork, refused while it runs, makes the MCU
// forget it: address 0, its flash page wiped (RE 2026-12-27,
// re_reports/20261227/ctrl_pairing_open.md). On a hub they would drop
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
