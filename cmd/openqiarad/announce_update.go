package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/caligone/openqiara/internal/mqtt"
	"github.com/caligone/openqiara/internal/ota"
)

const (
	announceEvery = 6 * time.Hour
	// announceRetry: a start takes the latest release off the broker, and
	// the router may come back minutes after us from a power cut. Doubled at
	// each failure, for a camera kept off the Internet.
	announceRetry = time.Minute
)

// announceUpdates tells Home Assistant which version runs and which one is
// out, whether the automatic update is on or not. It installs nothing. Blocks
// until ctx is done.
func announceUpdates(ctx context.Context, check func(ctx context.Context, force bool) (*ota.CheckResult, error), publish func(context.Context, mqtt.UpdateState) error, logger *slog.Logger) {
	tell := func(res *ota.CheckResult) {
		if err := publish(ctx, updateState(version, res)); err != nil {
			logger.Warn("mqtt: publish update state failed", "error", err)
		}
	}
	// At once, nothing checked yet: what the broker retains is from before
	// the start, maybe from before an update.
	tell(&ota.CheckResult{})

	wait, retry := announceRetry, announceRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		res, err := check(ctx, false)
		if err != nil {
			logger.Warn("OTA: release check failed", "error", err)
			wait, retry = retry, min(2*retry, announceEvery)
			continue
		}
		tell(res)
		wait, retry = announceEvery, announceRetry
	}
}

// updateState is what a check tells Home Assistant. The latest release is
// left out when it cannot be compared with the one that runs: a local build,
// a release no longer listed.
func updateState(installed string, res *ota.CheckResult) mqtt.UpdateState {
	state := mqtt.UpdateState{InstalledVersion: installed}
	if res.Newer || res.Latest.TagName == installed {
		state.LatestVersion = res.Latest.TagName
		state.ReleaseURL = res.Latest.HTMLURL
	}
	return state
}
