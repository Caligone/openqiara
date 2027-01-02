//go:build !linux

package vpn

import (
	"errors"
	"log/slog"
	"net/netip"
)

func open(netip.Addr, []int, *slog.Logger) (tunnel, error) {
	return nil, errors.New("vpn: only on the camera")
}
