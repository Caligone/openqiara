package main

import (
	"cmp"
	"log/slog"
	"net/netip"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/vpn"
)

// newVPN lets phones from outside reach the page and, if it is on, RTSP.
func newVPN(cfg config.Config, store *config.Store, webAddr string, logger *slog.Logger) *vpn.Manager {
	ports := []int{parseListenPort(webAddr)}
	if cfg.RTSP.Enabled {
		ports = append(ports, cmp.Or(parseListenPort(cfg.RTSP.Listen), 8554))
	}
	return vpn.New(store, func() (netip.Addr, error) {
		a, err := hubAddr(webAddr)
		return a.Addr(), err
	}, ports, logger)
}
