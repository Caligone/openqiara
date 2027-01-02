package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caligone/openqiara/internal/mqtt"
	"github.com/caligone/openqiara/internal/ota"
)

func TestUpdateState(t *testing.T) {
	latest := func(tag string) ota.Release { return ota.Release{TagName: tag, HTMLURL: "https://example.org/" + tag} }
	for _, tc := range []struct {
		name, installed string
		res             ota.CheckResult
		want            mqtt.UpdateState
	}{
		{"newer", "v0.1.0", ota.CheckResult{Latest: latest("v0.2.0"), Newer: true},
			mqtt.UpdateState{InstalledVersion: "v0.1.0", LatestVersion: "v0.2.0", ReleaseURL: "https://example.org/v0.2.0"}},
		{"up to date", "v0.1.0", ota.CheckResult{Latest: latest("v0.1.0")},
			mqtt.UpdateState{InstalledVersion: "v0.1.0", LatestVersion: "v0.1.0", ReleaseURL: "https://example.org/v0.1.0"}},
		// The release that runs was withdrawn: the latest may be older.
		{"not comparable", "v0.1.0", ota.CheckResult{Latest: latest("v0.0.9"), UpdateNeeded: true},
			mqtt.UpdateState{InstalledVersion: "v0.1.0"}},
		{"local build", "dev", ota.CheckResult{Latest: latest("v0.2.0")}, mqtt.UpdateState{InstalledVersion: "dev"}},
	} {
		if got := updateState(tc.installed, &tc.res); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Told at the start, then after each check that succeeds. A failure is tried
// again soon, less and less often, until the next success.
func TestAnnounceUpdates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Hour)
		defer cancel()
		start := time.Now()
		var checks, told []time.Duration
		check := func(context.Context, bool) (*ota.CheckResult, error) {
			checks = append(checks, time.Since(start))
			if n := len(checks); n <= 3 || n == 5 {
				return nil, errors.New("no network")
			}
			return &ota.CheckResult{}, nil
		}
		publish := func(context.Context, mqtt.UpdateState) error {
			told = append(told, time.Since(start))
			return nil
		}
		announceUpdates(ctx, check, publish, slog.New(slog.DiscardHandler))

		const m, h = time.Minute, time.Hour
		if want := []time.Duration{m, 2 * m, 4 * m, 8 * m, 6*h + 8*m, 6*h + 9*m}; !slices.Equal(checks, want) {
			t.Errorf("checked at %v, want %v", checks, want)
		}
		if want := []time.Duration{0, 8 * m, 6*h + 9*m}; !slices.Equal(told, want) {
			t.Errorf("told at %v, want %v", told, want)
		}
	})
}
