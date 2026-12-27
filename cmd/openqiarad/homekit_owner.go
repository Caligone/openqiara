package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// A camera's HomeKit identity sits on its card, and a second camera often
// starts from a copy of the first one's: with the same identity, Home would
// take the two for one. ownerFile, in the HomeKit directory, names the
// camera it belongs to by its MAC address.
const (
	homeKitDir = "/data/homekit"
	ownerFile  = "owner"
)

func ownMAC() string {
	b, _ := os.ReadFile("/sys/class/net/ssv0/address")
	return strings.TrimSpace(string(b))
}

// dropForeignHomeKit removes the HomeKit identity of a camera that becomes a
// satellite, unless a satellite with that MAC made it: installed again, it
// stays in Home. One with no owner comes from a hub.
func dropForeignHomeKit(dir, mac string, logger *slog.Logger) {
	if mac == "" { // not known yet: rather keep a double than lose the only one
		return
	}
	if b, err := os.ReadFile(filepath.Join(dir, ownerFile)); err == nil && strings.TrimSpace(string(b)) == mac {
		return
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		logger.Error("satellite: dropping the hub's HomeKit identity failed", "error", err)
		return
	}
	logger.Info("satellite: HomeKit identity of a hub dropped, add this camera to Home")
}

// ownHomeKit marks the HomeKit identity as this camera's.
func ownHomeKit(dir, mac string) error {
	if mac == "" {
		return errors.New("no MAC address yet")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ownerFile), []byte(mac+"\n"), 0o644)
}
