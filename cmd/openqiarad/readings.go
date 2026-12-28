package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/health"
)

// readEvery is how often the camera's air sensor and its health are read.
// Both change slowly, and the air sensor needs a few minutes after a power up
// before its readings mean anything: the first one waits as long.
const readEvery = 5 * time.Minute

// watchReadings hands over what the camera reads of its air and of itself.
// air is nil when its sensor did not answer.
func watchReadings(ctx context.Context, set func(*airquality.Air, *health.Health), log *slog.Logger) {
	tick := time.NewTicker(readEvery)
	defer tick.Stop()
	var airFailing, healthFailing bool
	warn := func(failing *bool, what string, err error) {
		if err != nil && !*failing {
			log.Warn("camera: "+what+" not read", "error", err)
		}
		*failing = err != nil
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var air *airquality.Air
		a, err := airquality.Read(ctx)
		if err == nil {
			air = &a
		}
		warn(&airFailing, "air", err)
		h, err := health.Read()
		warn(&healthFailing, "health", err)
		set(air, &h)
	}
}
