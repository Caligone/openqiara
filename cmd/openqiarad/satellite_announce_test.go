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
	"strings"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/hlevents"
	"github.com/caligone/openqiara/internal/satellite"
)

// fakeHub answers announces signed with key as a hub does.
func fakeHub(t *testing.T, key satellite.Key, settings func() satellite.Settings) *httptest.Server {
	t.Helper()
	var challenges satellite.Challenges
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e, challenge, ok := challenges.Check([]satellite.Key{key}, r.Header.Get("Authorization"), body)
		w.Header().Set(satellite.ChallengeHeader, challenge)
		if r.URL.Path != satellite.AnnouncePath || !ok {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		answer, _ := json.Marshal(settings())
		w.Header().Set(satellite.ProofHeader, e.Prove(answer))
		_, _ = w.Write(answer)
	}))
	t.Cleanup(hub.Close)
	return hub
}

// TestAnnouncerImpostor: whoever took the hub's address learns no key and
// changes nothing.
func TestAnnouncerImpostor(t *testing.T) {
	key := satellite.Key{1, 2, 3}
	var heard string
	answer, _ := json.Marshal(satellite.Settings{Name: "x", HomeKitEnabled: true, HomeKitPin: "11122333", Release: "v9", EraseRecordings: true})
	for name, proof := range map[string]string{"no proof": "", "a wrong one": func() string {
		e, _ := satellite.NewExchange(satellite.Key{9}, "", nil)
		return e.Prove(answer)
	}()} {
		impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			heard += r.Header.Get("Authorization")
			w.Header().Set(satellite.ProofHeader, proof)
			_, _ = w.Write(answer)
		}))
		defer impostor.Close()
		a := &announcer{store: config.NewStore(filepath.Join(t.TempDir(), "config.json")), log: slog.New(slog.DiscardHandler),
			client: impostor.Client(), restart: func() { t.Error("restarted") },
			install: func(string) error { t.Error("installed"); return nil }, erase: func() error { t.Error("erased"); return nil }}
		before := a.store.Get().HomeKit
		if err := a.announce(context.Background(), satellite.Link{Hub: netip.MustParseAddrPort(impostor.Listener.Addr().String()), Key: key}); err == nil {
			t.Errorf("%s: answer accepted", name)
		}
		if a.store.Get().HomeKit != before {
			t.Errorf("%s: settings applied", name)
		}
	}
	if heard == "" || strings.Contains(heard, key.String()) {
		t.Errorf("the impostor heard %q", heard)
	}
}

// TestAnnouncer: a link received over the radio is kept, the hub hears from
// the satellite, whose settings follow and restart it once.
func TestAnnouncer(t *testing.T) {
	key := satellite.Key{1, 2, 3}
	hub := fakeHub(t, key, func() satellite.Settings {
		return satellite.Settings{Name: "Garage", HomeKitEnabled: true, HomeKitPin: "11122333"}
	})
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
	// The hub signs its cookie with it, and it never goes over the network.
	if got := a.store.Get().Admin.SessionKey; got != link.Key.SessionKey() {
		t.Errorf("session key %q, not the one the hub works out", got)
	}
	if hk := a.store.Get().HomeKit; !hk.Enabled || !hk.Camera.Enabled || hk.Pin != "11122333" || hk.Camera.Name != "Garage" {
		t.Errorf("HomeKit %+v", hk)
	}
	if err := a.announce(ctx, link); err != nil || len(restarted) != 0 {
		t.Errorf("same settings again: %v, %d restart", err, len(restarted))
	}
}

// TestAnnouncerDetections: only a change of who is in sight wakes the
// announcer, and HomeKit's motion stays on while either is.
func TestAnnouncerDetections(t *testing.T) {
	a := &announcer{changed: make(chan struct{}, 1)}
	var motion bool
	sink := a.detections(func(on bool) { motion = on })
	woken := func() bool {
		select {
		case <-a.changed:
			return true
		default:
			return false
		}
	}
	for i, st := range []struct {
		det                       hlevents.Detection
		human, pet, motion, woken bool
	}{
		{hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: "1", Present: true}, true, false, true, true},
		{hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: "2", Present: true}, true, false, true, false},
		{hlevents.Detection{Class: hlevents.IVClassPet, ObjectID: "3", Present: true}, true, true, true, true},
		{hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: "1"}, true, true, true, false},
		{hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: "2"}, false, true, true, true},
		{hlevents.Detection{Class: "other", ObjectID: "4", Present: true}, false, true, true, false},
		{hlevents.Detection{Class: hlevents.IVClassPet, ObjectID: "3"}, false, false, false, true},
		// The same one, a person then a pet, leaves as a pet.
		{hlevents.Detection{Class: hlevents.IVClassHuman, ObjectID: "5", Present: true}, true, false, true, true},
		{hlevents.Detection{Class: hlevents.IVClassPet, ObjectID: "5", Present: true}, false, true, true, true},
		{hlevents.Detection{Class: hlevents.IVClassPet, ObjectID: "5"}, false, false, false, true},
	} {
		sink(st.det)
		if a.human.Load() != st.human || a.pet.Load() != st.pet || motion != st.motion || woken() != st.woken {
			t.Errorf("step %d: human %v pet %v motion %v", i, a.human.Load(), a.pet.Load(), motion)
		}
	}
}

// TestAnnouncerFollow: a failed install is not tried again at every announce.
func TestAnnouncerFollow(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = "v1"
	var installed []string
	a := &announcer{log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		install: func(tag string) error { installed = append(installed, tag); return nil }}
	a.follow("")
	a.follow("v1")
	a.follow("v2")
	a.follow("v2")
	a.lastTry = time.Now().Add(-2 * installEvery)
	a.follow("v2")
	if len(installed) != 2 || installed[0] != "v2" {
		t.Errorf("installed %v", installed)
	}
}

// TestAnnouncerErasesRecordings: when the hub asks for it, and only then.
func TestAnnouncerErasesRecordings(t *testing.T) {
	erased := make(chan struct{}, 5)
	ask := false
	hub := fakeHub(t, satellite.Key{}, func() satellite.Settings { return satellite.Settings{EraseRecordings: ask} })
	a := &announcer{store: config.NewStore(filepath.Join(t.TempDir(), "config.json")), log: slog.New(slog.DiscardHandler),
		client: hub.Client(), restart: func() {}, erase: func() error { erased <- struct{}{}; return nil }}
	link := satellite.Link{Hub: netip.MustParseAddrPort(hub.Listener.Addr().String())}

	if err := a.announce(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	select {
	case <-erased:
		t.Fatal("erased without being asked")
	case <-time.After(50 * time.Millisecond):
	}
	ask = true
	if err := a.announce(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	select {
	case <-erased:
	case <-time.After(5 * time.Second):
		t.Fatal("not erased")
	}
}
