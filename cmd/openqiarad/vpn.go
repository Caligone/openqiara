package main

import (
	"cmp"
	"context"
	"log/slog"
	"net/netip"
	"time"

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

// runVPN starts m. stop waits for its firewall rules to be gone: they would
// outlive the program.
func runVPN(ctx context.Context, m *vpn.Manager) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}
