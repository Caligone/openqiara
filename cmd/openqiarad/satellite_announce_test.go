package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/satellite"
)

// TestAnnouncer: a link received over the radio is kept, the hub hears from
// the satellite, whose settings follow and restart it once.
func TestAnnouncer(t *testing.T) {
	key := satellite.Key{1, 2, 3}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != satellite.AnnouncePath || r.Header.Get("Authorization") != "Bearer "+key.String() {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(satellite.Settings{Name: "Garage", HomeKitEnabled: true, HomeKitPin: "11122333"})
	}))
	defer hub.Close()
	dir := t.TempDir()
	links := make(chan satellite.Link, 1)
	restarted := make(chan struct{}, 2)
	a := &announcer{path: filepath.Join(dir, "satellite"), store: config.NewStore(filepath.Join(dir, "config.json")),
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), links: links, client: hub.Client(),
		restart: func() { restarted <- struct{}{} }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.run(ctx)

	link := satellite.Link{Hub: netip.MustParseAddrPort(hub.Listener.Addr().String()), Key: key}
	links <- link
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("settings never applied")
	}
	if got, ok := a.load(); !ok || got != link {
		t.Errorf("link kept: %+v %v", got, ok)
	}
	if hk := a.store.Get().HomeKit; !hk.Enabled || !hk.Camera.Enabled || hk.Pin != "11122333" || hk.Camera.Name != "Garage" {
		t.Errorf("HomeKit %+v", hk)
	}
	if err := a.announce(ctx, link); err != nil || len(restarted) != 0 {
		t.Errorf("same settings again: %v, %d restart", err, len(restarted))
	}
}
