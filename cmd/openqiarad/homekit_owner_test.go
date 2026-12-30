package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/caligone/openqiara/internal/config"
)

func TestDropForeignHomeKit(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const mine = "02:00:00:00:00:01"
	for _, tc := range []struct {
		name, owner, mac string
		kept             bool
	}{
		{"mine", mine, mine, true},
		{"another satellite's", "02:00:00:00:00:02", mine, false},
		{"a hub's", "", mine, false},
		{"MAC unknown", "", "", true},
	} {
		dir := filepath.Join(t.TempDir(), "homekit")
		if err := os.MkdirAll(filepath.Join(dir, "camera"), 0o755); err != nil {
			t.Fatal(err)
		}
		if tc.owner != "" {
			if err := ownHomeKit(dir, tc.owner); err != nil {
				t.Fatal(err)
			}
		}
		dropForeignHomeKit(dir, tc.mac, log)
		if _, err := os.Stat(filepath.Join(dir, "camera")); (err == nil) != tc.kept {
			t.Errorf("%s: kept %v, want %v", tc.name, err == nil, tc.kept)
		}
	}
}

func TestReplacePublicPin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hk      config.HomeKitConfig
		replace bool
	}{
		{"none", config.HomeKitConfig{Enabled: true}, true},
		{"public", config.HomeKitConfig{Enabled: true, Pin: config.PublicHomeKitPin}, true},
		{"chosen", config.HomeKitConfig{Enabled: true, Pin: "31415926"}, false},
		{"off", config.HomeKitConfig{}, false},
	} {
		store := config.NewStore(filepath.Join(t.TempDir(), "openqiara.json"))
		if err := store.Update(func(c *config.Config) { c.HomeKit = tc.hk }); err != nil {
			t.Fatal(err)
		}
		replacePublicPin(store, slog.New(slog.DiscardHandler))
		pin := store.Get().HomeKit.Pin
		if replaced := pin != tc.hk.Pin; replaced != tc.replace || (tc.replace && len(pin) != 8) {
			t.Errorf("%s: code %q", tc.name, pin)
		}
	}
}
