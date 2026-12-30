package vpn

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/router"
)

type fakeTunnel struct {
	set    []string
	state  string
	closed bool
}

func (f *fakeTunnel) Set(c string) error   { f.set = append(f.set, c); return nil }
func (f *fakeTunnel) Get() (string, error) { return f.state, nil }
func (f *fakeTunnel) Close()               { f.closed = true }

// fakeRouter opens the ports in allowed.
type fakeRouter struct {
	silent  bool
	slow    chan struct{} // answers once closed
	address string
	allowed []int
	opened  []int
}

func (f *fakeRouter) Address(ctx context.Context) (netip.Addr, error) {
	if f.slow != nil {
		select {
		case <-f.slow:
		case <-ctx.Done():
			return netip.Addr{}, ctx.Err()
		}
	}
	return netip.ParseAddr(f.address)
}
func (f *fakeRouter) Open(_ context.Context, outside, inside int, _ time.Duration) error {
	if inside != Port || !slices.Contains(f.allowed, outside) {
		return errors.New("refused")
	}
	f.opened = append(f.opened, outside)
	return nil
}
func (f *fakeRouter) Close(_ context.Context, outside int) error {
	f.opened = slices.DeleteFunc(f.opened, func(p int) bool { return p == outside })
	return nil
}

type home struct {
	*Manager
	path   string
	tun    *fakeTunnel
	box    *fakeRouter
	camera string
	asked  int
}

func newHome(t *testing.T, box *fakeRouter) *home {
	t.Helper()
	h := &home{box: box, camera: "192.168.1.30"}
	h.path = filepath.Join(t.TempDir(), "config.json")
	store := config.NewStore(h.path)
	h.Manager = New(store, func() (netip.Addr, error) { return netip.ParseAddr(h.camera) }, []int{80}, slog.New(slog.DiscardHandler))
	h.open = func(netip.Addr, []int, *slog.Logger) (tunnel, error) { h.tun = &fakeTunnel{}; return h.tun, nil }
	h.find = func(context.Context, netip.Addr) (gateway, error) {
		if box.silent {
			return nil, router.ErrSilent
		}
		return box, nil
	}
	h.public = func(context.Context) (netip.Addr, error) { h.asked++; return netip.MustParseAddr("198.51.100.9"), nil }
	return h
}

func (h *home) enable(t *testing.T) Status {
	t.Helper()
	if err := h.Enable(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	return h.Status()
}

func field(conf, name string) string {
	_, v, _ := strings.Cut(conf, name+" = ")
	v, _, _ = strings.Cut(v, "\n")
	return v
}

// TestRouterOpens: the router does it all, a phone gets in, then out.
func TestRouterOpens(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	if s := h.Status(); s.State != Off {
		t.Errorf("at first: %+v", s)
	}
	if _, _, err := h.AddPhone("x"); !errors.Is(err, ErrNotReady) {
		t.Errorf("a phone while off: %v", err)
	}
	if s := h.enable(t); s.State != Ready || !s.RouterOpened || s.Port != Port || h.asked != 0 {
		t.Fatalf("enabled: %+v, public server asked %d times", s, h.asked)
	}
	id, conf, err := h.AddPhone(" Téléphone de Camille ")
	if err != nil || id != 2 {
		t.Fatal(id, err)
	}
	c := h.store.Get().VPN
	network := netip.MustParsePrefix(c.Network)
	if field(conf, "Endpoint") != "203.0.113.7:52820" || field(conf, "Address") != host(network, 2).String()+"/32" ||
		field(conf, "AllowedIPs") != "192.168.1.30/32, "+host(network, 1).String()+"/32" {
		t.Errorf("configuration:\n%s", conf)
	}
	// Both sides hold each other's public key, and the phone's private one is
	// not kept.
	server, _ := publicKey(c.PrivateKey)
	phone, _ := publicKey(field(conf, "PrivateKey"))
	if field(conf, "PublicKey") != server || c.Phones[0].PublicKey != phone {
		t.Error("keys do not match")
	}
	if strings.Contains(fmt.Sprint(c), field(conf, "PrivateKey")) {
		t.Error("the phone's private key is kept")
	}
	hexKey, _ := keyHex(phone)
	if last := h.tun.set[len(h.tun.set)-1]; !strings.Contains(last, hexKey) || !strings.Contains(last, "allowed_ip="+host(network, 2).String()+"/32") {
		t.Errorf("tunnel told %q", last)
	}

	if p := h.Status().Phones[0]; p.Name != "Téléphone de Camille" || p.Connected || !p.LastSeen.IsZero() || p.Outdated {
		t.Errorf("before it comes: %+v", p)
	}
	seen := func(ago time.Duration, from string) {
		h.tun.state = fmt.Sprintf("private_key=00\npublic_key=%s\nendpoint=%s:4000\nlast_handshake_time_sec=%d\nlast_handshake_time_nsec=0\nerrno=0\n", hexKey, from, time.Now().Add(-ago).Unix())
	}
	seen(5*time.Second, "203.0.113.200")
	if p := h.Status().Phones[0]; !p.Connected || !p.Outside {
		t.Errorf("from outside: %+v", p)
	}
	seen(5*time.Second, "192.168.1.60")
	if p := h.Status().Phones[0]; !p.Connected || p.Outside {
		t.Errorf("from home: %+v", p)
	}
	h.refresh(context.Background(), false)
	if !h.store.Get().VPN.Phones[0].LastSeen.IsZero() {
		t.Error("written to the card while connected")
	}
	seen(time.Hour, "203.0.113.200")
	h.refresh(context.Background(), false)
	if h.store.Get().VPN.Phones[0].LastSeen.IsZero() || h.Status().Phones[0].Connected {
		t.Error("its last visit is not kept")
	}

	if err := h.RemovePhone(2); err != nil {
		t.Fatal(err)
	}
	if last := h.tun.set[len(h.tun.set)-1]; !strings.Contains(last, hexKey+"\nremove=true") || len(h.Status().Phones) != 0 {
		t.Errorf("removed: %q", last)
	}
	if err := h.RemovePhone(2); !errors.Is(err, ErrNoPhone) {
		t.Errorf("removed twice: %v", err)
	}
	tun := h.tun
	if err := h.Enable(context.Background(), false); err != nil || !tun.closed || len(h.box.opened) != 0 || h.Status().State != Off {
		t.Errorf("off: %v, closed %v, ports %v", err, tun.closed, h.box.opened)
	}
	if h.enable(t); h.store.Get().VPN.PrivateKey != c.PrivateKey {
		t.Error("another key once on again: the phones are lost")
	}
}

// TestQuarterOfPorts: an address shared by four, each with a quarter of the
// ports. The phones' own port stays first after that.
func TestQuarterOfPorts(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{36820}})
	if s := h.enable(t); s.State != Ready || s.Port != 36820 {
		t.Fatalf("%+v", s)
	}
	_, conf, err := h.AddPhone("a")
	if err != nil || field(conf, "Endpoint") != "203.0.113.7:36820" {
		t.Fatal(err, conf)
	}
	h.box.allowed = []int{Port, 36820}
	if h.Check(context.Background()); h.Status().Port != 36820 {
		t.Error("the port changed under the phones")
	}
}

func TestRouterSilent(t *testing.T) {
	h := newHome(t, &fakeRouter{silent: true})
	if s := h.enable(t); s.State != Closed || s.Port != Port || s.Camera != "192.168.1.30" || h.asked != 0 {
		t.Fatalf("%+v, public server asked %d times", s, h.asked)
	}
	if err := h.PortOpened(context.Background()); err != nil || h.asked != 1 {
		t.Fatal(err, h.asked)
	}
	_, conf, err := h.AddPhone("a")
	if err != nil || field(conf, "Endpoint") != "198.51.100.9:52820" || h.Status().RouterOpened {
		t.Fatal(err, conf)
	}
	h.Check(context.Background())
	if h.asked != 1 {
		t.Error("the public server is asked at each check")
	}
	// A domain name goes before what was found, and nobody is asked for it.
	if err := h.SetHost("maison.example.org"); err != nil {
		t.Fatal(err)
	}
	if !h.Status().Phones[0].Outdated {
		t.Error("the phone does not know the domain name, and nothing tells it")
	}
	conf, err = h.RenewPhone(2)
	if err != nil || field(conf, "Endpoint") != "maison.example.org:52820" || h.Status().Phones[0].Outdated {
		t.Error(err, conf)
	}
}

func TestSharedAddress(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "100.70.0.1", allowed: outsidePorts})
	if s := h.enable(t); s.State != Shared || len(h.box.opened) != 0 {
		t.Fatalf("%+v, ports %v", s, h.box.opened)
	}
	if _, _, err := h.AddPhone("a"); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	h.box.address = "203.0.113.7"
	if h.Check(context.Background()); h.Status().State != Ready {
		t.Errorf("its own address now: %+v", h.Status())
	}
}

// TestAddressesChange: a phone is told outdated when the home's or the
// camera's address is another one.
func TestAddressesChange(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	if _, _, err := h.AddPhone("a"); err != nil {
		t.Fatal(err)
	}
	h.box.address = "203.0.113.8"
	if h.Check(context.Background()); !h.Status().Phones[0].Outdated {
		t.Error("the home moved")
	}
	h.box.address = "203.0.113.7"
	if h.Check(context.Background()); h.Status().Phones[0].Outdated {
		t.Error("the home is back")
	}
	if h.camera = "192.168.1.31"; !h.Status().Phones[0].Outdated {
		t.Error("the camera moved")
	}
}

func TestNames(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	for _, name := range []string{"", "  ", strings.Repeat("é", 41)} {
		if _, _, err := h.AddPhone(name); !errors.Is(err, ErrName) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for i := range maxPhones {
		if _, _, err := h.AddPhone(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := h.AddPhone("one more"); !errors.Is(err, ErrTooMany) {
		t.Error(err)
	}
	for host, ok := range map[string]bool{"": true, "maison.example.org": true, "203.0.113.7": true, "x": false, "a b.fr": false,
		"a.fr\nallowed_ip=0.0.0.0/0": false, "192.168.1.30": false, "0.0.0.0": false, "1.2.3": false, "100.70.0.1": false, "2001:db8::1": false, "http://a.fr": false, "a..fr": false} {
		if err := h.SetHost(host); (err == nil) != ok {
			t.Errorf("SetHost(%q) = %v", host, err)
		}
	}
}

func TestPublicAddress(t *testing.T) {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	go func() {
		b := make([]byte, 100)
		n, from, err := c.ReadFrom(b)
		if err != nil || n != 20 {
			return
		}
		a := binary.BigEndian.AppendUint16(nil, 0x0101)
		a = append(a, 0, 20)
		a = append(a, b[4:20]...)
		a = append(a, 0x80, 0x22, 0, 3, 'a', 'b', 'c', 0) // SOFTWARE, padded
		a = append(a, 0, 0x20, 0, 8, 0, 1, 0, 0)
		a = binary.BigEndian.AppendUint32(a, 0xcb007107^stunCookie)
		_, _ = c.WriteTo(a, from)
	}()
	if a, err := publicAddress(context.Background(), c.LocalAddr().String()); err != nil || a.String() != "203.0.113.7" {
		t.Errorf("%v %v", a, err)
	}
	for _, b := range [][]byte{nil, make([]byte, 20), append([]byte{1, 1, 0, 0}, make([]byte, 18)...)} {
		if a, ok := stunAddress(b, make([]byte, 12)); ok {
			t.Errorf("% x: %v", b, a)
		}
	}
}

// later has the next question to the router due.
func (h *home) later() {
	h.mu.Lock()
	h.next = time.Now()
	h.mu.Unlock()
	h.refresh(context.Background(), false)
}

// TestPowerCut: the camera starts before the router, and one answer lost does
// not shut the way in.
func TestPowerCut(t *testing.T) {
	h := newHome(t, &fakeRouter{silent: true, address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	h.mu.Lock()
	soon := time.Until(h.next) <= time.Minute
	h.mu.Unlock()
	if !soon {
		t.Error("the router is not asked again within a minute")
	}
	h.box.silent = false
	if h.later(); h.Status().State != Ready {
		t.Fatalf("the router is up: %+v", h.Status())
	}
	h.box.silent = true
	if h.later(); h.Status().State != Ready || !h.Status().RouterOpened {
		t.Errorf("one answer lost: %+v", h.Status())
	}
	h.mu.Lock()
	h.door.at = time.Now().Add(-lease)
	h.mu.Unlock()
	if h.later(); h.Status().State != Closed {
		t.Errorf("its lease is over: %+v", h.Status())
	}
}

// TestPortClosedInTheEnd: off while the router is silent, the port is closed
// once it answers.
func TestPortClosedInTheEnd(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	h.box.silent = true
	if err := h.Enable(context.Background(), false); err != nil || len(h.box.opened) != 1 {
		t.Fatal(err, h.box.opened)
	}
	h.box.silent = false
	if h.later(); len(h.box.opened) != 0 || h.store.Get().VPN.RouterPort != 0 {
		t.Errorf("still open: %v", h.box.opened)
	}
}

// TestPortOpenedTooSoon: turning it off and on starts over.
func TestPortOpenedTooSoon(t *testing.T) {
	h := newHome(t, &fakeRouter{silent: true})
	h.enable(t)
	if err := h.PortOpened(context.Background()); err != nil || h.Status().State != Ready {
		t.Fatal(err, h.Status())
	}
	_ = h.Enable(context.Background(), false)
	if s := h.enable(t); s.State != Closed {
		t.Errorf("%+v", s)
	}
}

// TestTwoRouters: behind another router, the user opens the port in both.
func TestTwoRouters(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "192.168.0.2"})
	if s := h.enable(t); s.State != Shared {
		t.Fatalf("%+v", s)
	}
	if err := h.PortOpened(context.Background()); err != nil || h.Status().State != Ready {
		t.Fatal(err, h.Status())
	}
	if _, conf, err := h.AddPhone("a"); err != nil || field(conf, "Endpoint") != "198.51.100.9:52820" {
		t.Error(err, conf)
	}
}

// TestStolenPhone: taken out at once, router busy or card full.
func TestStolenPhone(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	for range 2 {
		if _, _, err := h.AddPhone("a"); err != nil {
			t.Fatal(err)
		}
	}
	h.box.slow = make(chan struct{})
	asking := make(chan struct{})
	go func() { h.Check(context.Background()); close(asking) }()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	if err := h.RemovePhone(2); err != nil || time.Since(start) > time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
	close(h.box.slow)
	<-asking

	dir := filepath.Dir(h.path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	key, _ := keyHex(h.store.Get().VPN.Phones[0].PublicKey)
	if err := h.RemovePhone(3); err == nil {
		t.Skip("the directory is written to all the same (root)")
	}
	if last := h.tun.set[len(h.tun.set)-1]; !strings.Contains(last, key+"\nremove=true") {
		t.Errorf("card full, the phone stays in: %q", last)
	}
	tun := h.tun
	if err := h.Enable(context.Background(), false); err == nil || !tun.closed {
		t.Errorf("card full, turned off: %v, closed %v", err, tun.closed)
	}
	if h.refresh(context.Background(), false); !tun.closed || h.Status().State == Ready {
		t.Error("it came back by itself")
	}
}

// TestEnabledTwice: two pages at once draw one key.
func TestEnabledTwice(t *testing.T) {
	for range 50 {
		h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { _ = h.Enable(context.Background(), true) })
		}
		wg.Wait()
		key, _ := keyHex(h.store.Get().VPN.PrivateKey)
		if !strings.Contains(h.tun.set[0], "private_key="+key) {
			t.Fatal("the tunnel holds another key than the QR codes will")
		}
	}
}

// TestStop: the program stopping takes the tunnel down, and leaves the port to
// its next start.
func TestStop(t *testing.T) {
	h := newHome(t, &fakeRouter{address: "203.0.113.7", allowed: []int{Port}})
	h.enable(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(ctx)
	if !h.tun.closed || len(h.box.opened) == 0 {
		t.Errorf("tunnel closed: %v, ports: %v", h.tun.closed, h.box.opened)
	}
}
