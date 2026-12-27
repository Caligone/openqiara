package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
)

// minUptime is how long the camera must have run before it reboots for want
// of a picture: a reboot that did not bring it back is not worth another
// right away.
const minUptime = time.Hour

// rebootForVideo restarts the camera when its video is dead (#139), alarm
// armed or not: a camera that sees nothing guards nothing, and meanwhile,
// for about a minute, the siren keeps the alarm and hears the sensors
// itself.
func rebootForVideo(logger *slog.Logger) func() {
	return func() {
		b, _ := os.ReadFile("/proc/uptime")
		up, err := parseUptime(string(b))
		if err != nil {
			logger.Error("video: no picture any more, resuming does not help, and the uptime cannot be read", "error", err)
			return
		}
		if up < minUptime {
			logger.Error("video: no picture, resuming does not help, but the camera has just restarted", "uptime", up)
			return
		}
		logger.Error("video: no picture any more, resuming does not help, rebooting", "uptime", up)
		_ = exec.Command("sync").Run()
		_ = exec.Command("reboot").Run()
	}
}

// parseUptime reads /proc/uptime: the seconds since the boot, then the idle
// ones.
func parseUptime(s string) (time.Duration, error) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0, errors.New("empty")
	}
	d, err := time.ParseDuration(f[0] + "s")
	if err != nil {
		return 0, fmt.Errorf("uptime: %w", err)
	}
	return d.Truncate(time.Second), nil
}
