package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"os"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/ntfy"
)

// ntfyServer is where the phone alerts go, nowhere when they are off.
func ntfyServer(c config.NtfyConfig) ntfy.Server {
	if c.EventsMode() == "none" {
		return ntfy.Server{}
	}
	return ntfy.Server{URL: cmp.Or(c.Server, ntfy.DefaultURL), Topic: c.Topic, Token: c.Token}
}

// ntfyCamera names this camera to the ntfy server, from the MAC address of its
// Wi-Fi: that of eth0 is the same on every camera. Hashed: the server has no
// use for it. Empty as long as the Wi-Fi is not there.
func ntfyCamera(mac string) string {
	if mac == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(mac))
	return "openqiara-" + hex.EncodeToString(sum[:6])
}

// bootMarker is in memory: gone with the power, still there when openqiarad
// alone restarts.
const bootMarker = "/tmp/openqiarad.started"

// firstStart tells a camera that starts from an openqiarad that restarts. In
// doubt, it restarts: better no message than one at each try.
func firstStart(marker string) bool {
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
