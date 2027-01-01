package main

import (
	"path/filepath"
	"testing"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

func TestNtfyServer(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  config.NtfyConfig
		want ntfy.Server
	}{
		"never set":   {},
		"off":         {cfg: config.NtfyConfig{Events: "none", Topic: "t", Token: "k"}},
		"no topic":    {cfg: config.NtfyConfig{Events: "alarm"}},
		"ntfy.sh":     {cfg: config.NtfyConfig{Events: "alarm", Topic: "t"}, want: ntfy.Server{URL: "https://ntfy.sh", Topic: "t"}},
		"one's own":   {cfg: config.NtfyConfig{Events: "alarm", Topic: "t", Server: "http://nas:8080", Token: "k"}, want: ntfy.Server{URL: "http://nas:8080", Topic: "t", Token: "k"}},
		"unknown one": {cfg: config.NtfyConfig{Events: "often", Topic: "t"}},
	} {
		if got := ntfyServer(tc.cfg); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestNtfyCamera(t *testing.T) {
	const mac = "02:00:00:00:00:01"
	a, b := ntfyCamera(mac), ntfyCamera("02:00:00:00:00:02")
	if a == b || a != ntfyCamera(mac) || len(a) != len("openqiara-")+12 {
		t.Errorf("two cameras are %q and %q", a, b)
	}
	if got := ntfyCamera(""); got != "" {
		t.Errorf("without an address: %q, want none", got)
	}
}

func TestFirstStart(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	if !firstStart(marker) || firstStart(marker) || firstStart(marker) {
		t.Error("a camera starts once, openqiarad as often as it likes")
	}
	if firstStart(filepath.Join(marker, "nowhere")) {
		t.Error("nothing to tell them apart: taken for a camera that starts")
	}
}
