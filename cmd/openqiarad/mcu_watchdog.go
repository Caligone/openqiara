package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The MCU's hardware watchdog (RE 2026-10-10, re_reports/20261010/
// watchdog.md): charmux links its channel 3 to UDP 127.0.0.1:8005→8004,
// and only datagrams from 8005 get through. One byte per command, no
// answer: 0x05 arms it for 5 min, again and again. 0x03 and 0x04 reset the
// camera at once when they come late: never sent here. Armed for 2 min when
// the MCU starts, it cannot be disarmed: whoever holds 8005 must feed it.
const (
	mcuWatchdogFeed  = 0x05
	mcuWatchdogEvery = time.Minute
)

// A feed that fails is tried again feedTries times, feedRetryAfter apart,
// before the camera is rebooted (#140). Left to the MCU, the reset it ends
// with brings the camera up on the factory system in NAND (bank0), not on
// the SD card: seen on the boot after the MCU's firmware changed, where
// every feed failed with EPERM. A reboot comes back on the SD card, and
// there the feeds go through (hardware, 2026-12-26). The
// MCU arms its watchdog for 2 min when it starts: the retries must end well
// before.
const (
	feedTries      = 3
	feedRetryAfter = 5 * time.Second
)

// mcuWatchdog feeds the MCU's watchdog in place of the vendor's
// watchdog_mcu, which fed it only while the dead Free cloud's VPN kept
// exchanging keys. Fed while openqiarad is healthy, the camera restarts
// within 5 to 6 min of openqiarad stopping, or of health failing: a stuck
// gateway or alarm, hlcamd gone, a radio silent with a siren paired.
// Nothing outside the camera counts (Wi-Fi, MQTT, Home Assistant): a
// restart would not mend it, and the alarm works without.
type mcuWatchdog struct {
	local, mcu string // UDP addresses: 127.0.0.1:8005 and :8004 on the camera
	every      time.Duration
	retryAfter time.Duration // between the tries of a feed that failed
	health     func() error
	takeOver   func() error // stops watchdog_mcu
	// tookOver runs once the watchdog is held: what only watchdog_mcu
	// needed can go.
	tookOver func()
	// reboot restarts the camera when its watchdog cannot be fed.
	reboot func()
	logger *slog.Logger
}

func newMCUWatchdog(health func() error, logger *slog.Logger) *mcuWatchdog {
	return &mcuWatchdog{
		local: "127.0.0.1:8005", mcu: "127.0.0.1:8004", every: mcuWatchdogEvery, retryAfter: feedRetryAfter,
		health: health, logger: logger,
		takeOver: func() error {
			out, err := exec.Command("fbxupstartctl", "stop", "watchdog").CombinedOutput()
			if err != nil {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		tookOver: func() { stopDeadCloud(logger) },
		reboot:   func() { _ = exec.Command("reboot").Run() },
	}
}

// deadCloud are the vendor's services for the dead Free/Qiara cloud.
// myriadvpn, its VPN, kept watchdog_mcu feeding (and its death reboots
// the camera while watchdog_mcu runs: stopped only once the watchdog is
// ours). downloader polls an update URL our dnsmasq points at the camera
// itself and writes what it gets to the SD card. srt-daemon serves an SRT
// stream nothing uses since fbxhome is gone.
var deadCloud = []string{"myriadvpn", "downloader", "srt-daemon"}

func stopDeadCloud(logger *slog.Logger) {
	for _, svc := range deadCloud {
		if out, err := exec.Command("fbxupstartctl", "stop", svc).CombinedOutput(); err != nil {
			logger.Warn("watchdog: stopping a dead cloud service failed", "service", svc, "error", err,
				"output", strings.TrimSpace(string(out)))
		}
	}
	logger.Info("watchdog: dead cloud services stopped", "services", deadCloud)
}

// run takes the watchdog over and feeds it until ctx ends. The vendor's
// watchdog_mcu is never started again: its first command, 0x03, would reset
// the camera. If 8005 cannot be had, nothing feeds the watchdog and the
// camera restarts within 5 min, which is the way back. A feed that keeps
// failing reboots it.
func (w *mcuWatchdog) run(ctx context.Context) {
	if err := w.takeOver(); err != nil {
		w.logger.Warn("watchdog: stopping watchdog_mcu failed", "error", err)
	}
	conn, err := w.bind(ctx)
	if err != nil {
		w.logger.Error("watchdog: cannot hold the MCU's watchdog port, the camera will restart", "error", err)
		return
	}
	defer func() { _ = conn.Close() }()
	w.logger.Info("watchdog: feeding the MCU's watchdog", "every", w.every)
	if w.tookOver != nil {
		w.tookOver()
	}

	tick := time.NewTicker(w.every)
	defer tick.Stop()
	var failing error
	for {
		err := w.health()
		switch {
		case err == nil:
			if err := w.feed(ctx, conn); err != nil {
				if ctx.Err() != nil {
					return
				}
				w.logger.Error("watchdog: cannot feed the MCU's watchdog, rebooting before it resets the camera", "error", err)
				w.reboot()
				return
			}
			if failing != nil {
				w.logger.Info("watchdog: healthy again, feeding")
			}
		case failing == nil:
			w.logger.Error("watchdog: unhealthy, no longer feeding: the camera restarts within 6 min unless it mends", "error", err)
		}
		failing = err
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// feed sends the MCU one feed, trying again feedTries times if it fails.
func (w *mcuWatchdog) feed(ctx context.Context, conn io.Writer) error {
	var err error
	for try := 1; ; try++ {
		if _, err = conn.Write([]byte{mcuWatchdogFeed}); err == nil {
			return nil
		}
		w.logger.Warn("watchdog: feed failed", "error", err, "try", try)
		if try == feedTries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(w.retryAfter):
		}
	}
}

// bind takes the local port, which watchdog_mcu frees as it stops.
func (w *mcuWatchdog) bind(ctx context.Context) (*net.UDPConn, error) {
	laddr, err := net.ResolveUDPAddr("udp4", w.local)
	if err != nil {
		return nil, err
	}
	raddr, err := net.ResolveUDPAddr("udp4", w.mcu)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Minute)
	for {
		conn, err := net.DialUDP("udp4", laddr, raddr)
		if err == nil || time.Now().After(deadline) {
			return conn, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// hlcamdRunning tells whether hlcamd runs, as watchdog_mcu checked it (a
// ping on fbxbus there): the video pipeline, which openqiarad does not
// start again.
func hlcamdRunning() error { return processRunning(os.DirFS("/proc"), "hlcamd") }

// processRunning looks for a live process of that name in proc. One that
// died may stay there for good: hlcamd did, stuck in the video driver as it
// exited, and nothing but a reboot got rid of it (#139). Its state does not
// tell: a zombie once, in disk sleep (D) another time, as a live one may be.
// Its command line does: it goes with the memory, the first thing an exit
// gives back.
func processRunning(proc fs.FS, name string) error {
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return err
	}
	dead := false
	for _, e := range entries {
		stat, err := fs.ReadFile(proc, e.Name()+"/stat")
		if err != nil {
			continue // not a process, or gone since
		}
		// pid (name) …: the name may hold spaces and parentheses.
		open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
		if open < 0 || end < open || string(stat[open+1:end]) != name {
			continue
		}
		if cmdline, err := fs.ReadFile(proc, e.Name()+"/cmdline"); err == nil && len(cmdline) > 0 {
			return nil
		}
		dead = true
	}
	if dead {
		return fmt.Errorf("%s died and cannot be started again", name)
	}
	return fmt.Errorf("%s is not running", name)
}
