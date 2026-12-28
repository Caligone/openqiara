// Package airquality reads the camera's air sensor, an ENS160, through the
// vendor's service on fbxbus.
package airquality

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Air is a reading of the sensor.
type Air struct {
	Quality string `json:"quality"` // one of Qualities, which the vendor's service takes from ECO2
	ECO2    int    `json:"eco2"`    // CO₂ equivalent, ppm: estimated from the volatile compounds, not measured
	TVOC    int    `json:"tvoc"`    // volatile organic compounds, ppb
}

// Qualities is the vendor's scale, best first.
var Qualities = []string{"excellent", "good", "moderate", "poor", "unhealthy"}

// Read asks for the last reading.
func Read(ctx context.Context) (Air, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ens160ctl", "get", "value").Output()
	if err != nil {
		return Air{}, fmt.Errorf("ens160ctl: %w", err)
	}
	return parse(string(out))
}

// parse reads what ens160ctl prints, "key: value" lines. The temperature and
// the humidity it also gives are those inside the camera: left out.
func parse(out string) (Air, error) {
	fields := map[string]string{}
	for line := range strings.Lines(out) {
		if k, v, ok := strings.Cut(line, ":"); ok {
			fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	eco2, err1 := strconv.Atoi(fields["eco2"])
	tvoc, err2 := strconv.Atoi(fields["tvoc"])
	if err := errors.Join(err1, err2); err != nil {
		return Air{}, fmt.Errorf("ens160ctl: %w", err)
	}
	if !slices.Contains(Qualities, fields["aqi"]) {
		return Air{}, fmt.Errorf("ens160ctl: unknown quality %q", fields["aqi"])
	}
	return Air{Quality: fields["aqi"], ECO2: eco2, TVOC: tvoc}, nil
}
