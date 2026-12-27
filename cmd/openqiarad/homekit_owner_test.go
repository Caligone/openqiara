package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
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
