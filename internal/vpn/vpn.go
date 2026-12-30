// Package vpn lets the user's phones reach this camera from outside the home
// (#98), over WireGuard: its page and its video, nothing else of the home.
//
// No service stands in the middle, so the router has to let one UDP port in.
// The camera asks it to, over UPnP; if it does not answer, the user opens the
// port. Behind an address the provider shares between subscribers, nothing
// can come in: the user is told so.
package vpn

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/router"
)

// Port is WireGuard's, on this camera. Not its usual 51820: another VPN of the
// home may have it already.
const Port = 52820

// outsidePorts are asked to the router in turn. A provider that shares an
// address between four subscribers (Free) gives each a quarter of the ports:
// there is one in each quarter.
var outsidePorts = []int{Port, 20820, 36820, 4820}

const (
	lease       = 2 * time.Hour // of the port, renewed every routerEvery
	routerEvery = 30 * time.Minute
	routerWait  = 15 * time.Second // for the router, in all
	askEvery    = 24 * time.Hour   // the public server, for the home's address
	// connectedFor: a phone in use shakes hands again every 2 min.
	connectedFor = 3 * time.Minute
	maxPhones    = 20
)

// State is where the user is at.
type State string

const (
	Off      State = "off"
	Starting State = "starting"
	Ready    State = "ready"
	Closed   State = "closed" // the port: the user has to open it
	Shared   State = "shared" // the home's address: nothing can come in
	Failed   State = "failed"
)

// Errors the page shows.
var (
	ErrNotReady = errors.New("vpn: phones cannot reach the home yet")
	ErrNoPhone  = errors.New("vpn: no such phone")
	ErrName     = errors.New("vpn: a phone needs a name, 40 characters at most")
	ErrTooMany  = errors.New("vpn: too many phones")
	ErrHost     = errors.New("vpn: not a domain name nor an address")
)

// Status is what the page shows.
type Status struct {
	State State `json:"state"`
	// Port to open in the router, or that it opened, and Camera, where to
	// send it: this camera's address at home, which phones open too.
	Port   int    `json:"port"`
	Camera string `json:"camera"`
	Host   string `json:"host"` // the user's own domain name or address
	// RouterOpened: the router opened the port by itself.
	RouterOpened bool    `json:"router_opened"`
	Phones       []Phone `json:"phones"`
}

// Phone is a device let in.
type Phone struct {
	ID        int       `json:"id"`
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
	Outside   bool      `json:"outside"` // it comes from outside the home
	LastSeen  time.Time `json:"last_seen,omitzero"`
	// Outdated: the home or this camera has another address than its QR code
	// says.
	Outdated bool `json:"outdated"`
}

// gateway is a router.Router.
type gateway interface {
	Address(context.Context) (netip.Addr, error)
	Open(ctx context.Context, outside, inside int, lease time.Duration) error
	Close(ctx context.Context, outside int) error
}

// Manager keeps the way in as the configuration wants it.
type Manager struct {
	store *config.Store
	log   *slog.Logger
	local func() (netip.Addr, error) // this camera's address at home
	ports []int                      // what phones may reach

	// Replaced in tests.
	open   func(netip.Addr, []int, *slog.Logger) (tunnel, error)
	find   func(context.Context, netip.Addr) (gateway, error)
	public func(context.Context) (netip.Addr, error)

	work   sync.Mutex // one change at a time; held while the router is asked
	guests sync.Mutex // one change of the phones at a time, which does not wait for the router

	mu      sync.Mutex // what follows
	tun     tunnel
	stopped bool // turned off, saved or not
	failed  error
	door    door
	next    time.Time     // when to ask the router again
	pause   time.Duration // grows while it does not do as asked
	asked   time.Time     // the public server
}

// door is what the router said.
type door struct {
	at      time.Time // of its last answer, or of the first silence
	address netip.Addr
	port    int // open, 0 if it is not
}

// wait puts off the next question: a camera often starts before its router
// after a power cut, so soon at first. Called with mu held.
func (m *Manager) wait(done bool) {
	m.pause = min(max(2*m.pause, time.Minute), routerEvery)
	if done {
		m.pause = 0
		m.next = time.Now().Add(routerEvery)
		return
	}
	m.next = time.Now().Add(m.pause)
}

// New returns a manager; Run starts it.
func New(store *config.Store, local func() (netip.Addr, error), ports []int, log *slog.Logger) *Manager {
	return &Manager{store: store, log: log, local: local, ports: ports, open: open,
		find:   func(ctx context.Context, a netip.Addr) (gateway, error) { return router.Find(ctx, a) },
		public: func(ctx context.Context) (netip.Addr, error) { return publicAddress(ctx, stunServer) }}
}

// Run keeps the tunnel up and the port open until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		m.refresh(ctx, false)
		select {
		case <-ctx.Done():
			m.work.Lock()
			defer m.work.Unlock()
			m.down() // the port stays open for the next start, its lease ends otherwise
			return
		case <-tick.C:
		}
	}
}

// refresh brings all in line with the configuration. now: ask the router
// without waiting for its turn.
func (m *Manager) refresh(ctx context.Context, now bool) {
	m.work.Lock()
	defer m.work.Unlock()
	ctx, cancel := context.WithTimeout(ctx, routerWait) // from here: work may have been long to get
	defer cancel()
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped || !m.store.Get().VPN.Enabled {
		m.shut(ctx, now)
		return
	}
	err := m.up()
	m.mu.Lock()
	if err != nil && m.failed == nil {
		m.log.Error("vpn: not started", "error", err)
	}
	m.failed = err
	due := now || !time.Now().Before(m.next)
	m.mu.Unlock()
	if err != nil {
		return
	}
	if due {
		m.askRouter(ctx)
	}
	m.saveSeen()
}

// up starts the tunnel, if it is not, with its phones.
func (m *Manager) up() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tun != nil {
		return nil
	}
	c := m.store.Get().VPN // with mu held: no phone is let in or out meanwhile
	network, err := netip.ParsePrefix(c.Network)
	if err != nil {
		return err
	}
	conf, err := uapi(c, network)
	if err != nil {
		return err
	}
	t, err := m.open(host(network, 1), m.ports, m.log)
	if err != nil {
		return err
	}
	if err := t.Set(conf); err != nil {
		t.Close()
		return err
	}
	m.tun = t
	m.log.Info("vpn: up", "phones", len(c.Phones))
	return nil
}

func (m *Manager) down() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tun != nil {
		m.tun.Close()
		m.tun = nil
	}
}

// shut stops everything, the router's part included.
func (m *Manager) shut(ctx context.Context, now bool) {
	m.down()
	m.mu.Lock()
	m.door, m.failed = door{}, nil
	due := now || !time.Now().Before(m.next)
	m.mu.Unlock()
	port := m.store.Get().VPN.RouterPort
	if port == 0 || !due {
		return
	}
	r, err := m.router(ctx)
	if err == nil {
		err = r.Close(ctx, port)
	}
	m.mu.Lock()
	m.wait(err == nil)
	m.mu.Unlock()
	var refused *router.Error
	if err != nil && !errors.As(err, &refused) { // refused: it is not open any more
		m.log.Info("vpn: the router does not close the port yet", "port", port, "error", err)
		return
	}
	m.saveRouterPort(0)
}

func (m *Manager) saveRouterPort(port int) {
	if m.store.Get().VPN.RouterPort == port {
		return
	}
	if err := m.store.Update(func(c *config.Config) { c.VPN.RouterPort = port }); err != nil {
		m.log.Warn("vpn: router's port not saved", "error", err)
	}
}

func (m *Manager) router(ctx context.Context) (gateway, error) {
	a, err := m.local()
	if err != nil {
		return nil, err
	}
	return m.find(ctx, a)
}

// askRouter opens the port and learns the home's address.
func (m *Manager) askRouter(ctx context.Context) {
	d := door{at: time.Now()}
	r, err := m.router(ctx)
	answers := err == nil
	if answers {
		if d.address, err = r.Address(ctx); err != nil {
			m.log.Info("vpn: the router does not tell the home's address", "error", err)
		}
		if !d.address.IsValid() || !router.Shared(d.address) {
			d.port = m.openPort(ctx, r)
		}
	}
	c := m.store.Get().VPN
	m.mu.Lock()
	m.wait(d.port != 0)
	if last := m.door; !answers && last.port != 0 && time.Since(last.at) < lease {
		// One answer lost, or the router starting: its port has not changed yet.
		m.mu.Unlock()
		return
	}
	if m.door.at.IsZero() || m.door.port != d.port || m.door.address != d.address {
		m.log.Info("vpn: router asked", "answers", answers, "port", d.port, "shared", d.address.IsValid() && router.Shared(d.address), "error", err)
	}
	m.door = d
	ask := c.PortOpened && d.port == 0 && c.Host == "" && !router.Public(d.address) && time.Since(m.asked) > askEvery
	m.mu.Unlock()
	if d.port != 0 {
		m.saveRouterPort(d.port)
	}
	if ask {
		if err := m.askPublic(ctx); err != nil {
			m.log.Warn("vpn: the home's address was not found", "error", err)
		}
	}
}

// openPort returns the port the router lets in, 0 for none. The one phones
// know comes first.
func (m *Manager) openPort(ctx context.Context, r gateway) int {
	ports, known := outsidePorts, m.store.Get().VPN.RouterPort
	if known != 0 {
		ports = append([]int{known}, slices.DeleteFunc(slices.Clone(ports), func(p int) bool { return p == known })...)
	}
	for _, p := range ports {
		err := r.Open(ctx, p, Port, lease)
		if err != nil && p == known { // left to this camera's former address?
			_ = r.Close(ctx, p)
			err = r.Open(ctx, p, Port, lease)
		}
		if err == nil {
			return p
		}
		m.log.Info("vpn: port refused by the router", "port", p, "error", err)
	}
	return 0
}

// askPublic learns the home's address from the public server.
func (m *Manager) askPublic(ctx context.Context) error {
	a, err := m.public(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.asked = time.Now()
	m.mu.Unlock()
	return m.store.Update(func(c *config.Config) { c.VPN.Address = a.String() })
}

// endpoint is where phones knock, "" while it is not known or not open.
// Called with mu held.
func (m *Manager) endpoint(c config.VPNConfig) string {
	port := m.door.port
	if port == 0 && c.PortOpened {
		port = Port
	}
	at := c.Host
	if at == "" && router.Public(m.door.address) {
		at = m.door.address.String()
	}
	if at == "" && c.PortOpened {
		at = c.Address
	}
	if port == 0 || at == "" {
		return ""
	}
	return net.JoinHostPort(at, strconv.Itoa(port))
}

// Status tells where things are at.
func (m *Manager) Status() Status {
	c := m.store.Get().VPN
	camera := ""
	if a, err := m.local(); err == nil {
		camera = a.String()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Port: Port, Camera: camera, Host: c.Host, RouterOpened: m.door.port != 0, Phones: []Phone{}}
	if m.door.port != 0 {
		s.Port = m.door.port
	}
	endpoint := m.endpoint(c)
	switch {
	case !c.Enabled || m.stopped:
		s.State = Off
	case m.failed != nil:
		s.State = Failed
	case m.door.at.IsZero():
		s.State = Starting
	case endpoint != "":
		s.State = Ready
	case m.door.address.IsValid() && router.Shared(m.door.address):
		s.State = Shared
	default:
		s.State = Closed
	}
	now := m.peers()
	for _, p := range c.Phones {
		ph := Phone{ID: p.ID, Name: p.Name, LastSeen: p.LastSeen}
		if q := now[p.PublicKey]; q.seen.After(ph.LastSeen) {
			ph.LastSeen = q.seen
			ph.Connected = time.Since(q.seen) < connectedFor
			ph.Outside = q.from.IsValid() && !q.from.IsPrivate()
		}
		ph.Outdated = endpoint != "" && p.Endpoint != endpoint || camera != "" && p.Camera != camera
		s.Phones = append(s.Phones, ph)
	}
	return s
}

// peers is each phone's state in the tunnel. Called with mu held.
func (m *Manager) peers() map[string]peer {
	if m.tun == nil {
		return nil
	}
	state, err := m.tun.Get()
	if err != nil {
		m.log.Warn("vpn: state not read", "error", err)
		return nil
	}
	return peers(state)
}

// saveSeen keeps when each phone was last there, once it has left: the card
// is not written to while it is used.
func (m *Manager) saveSeen() {
	m.mu.Lock()
	now := m.peers()
	m.mu.Unlock()
	left := func(p config.VPNPhone) bool {
		seen := now[p.PublicKey].seen
		return seen.After(p.LastSeen) && time.Since(seen) > connectedFor
	}
	if !slices.ContainsFunc(m.store.Get().VPN.Phones, left) {
		return
	}
	if err := m.store.Update(func(c *config.Config) {
		for i, p := range c.VPN.Phones {
			if left(p) {
				c.VPN.Phones[i].LastSeen = now[p.PublicKey].seen
			}
		}
	}); err != nil {
		m.log.Warn("vpn: last visits not saved", "error", err)
	}
}

// Enable turns the way in on or off. Phones are kept.
func (m *Manager) Enable(ctx context.Context, on bool) error {
	private, _, err := newKeys()
	if err != nil {
		return err
	}
	network := m.newNetwork().String()
	err = m.store.Update(func(c *config.Config) {
		c.VPN.Enabled = on
		if on && c.VPN.PrivateKey == "" { // the first time only: phones know it
			c.VPN.PrivateKey, c.VPN.Network = private, network
		}
		if !on {
			c.VPN.PortOpened, c.VPN.Address = false, ""
		}
	})
	if on && err != nil {
		return err
	}
	// Off is off, even with a full card: at least until the next start.
	m.mu.Lock()
	m.stopped = !on
	m.mu.Unlock()
	m.refresh(ctx, true)
	return err
}

// newNetwork draws the tunnel's addresses, away from the home's and unlikely
// to be those of a Wi-Fi a phone goes through.
func (m *Manager) newNetwork() netip.Prefix {
	home, _ := m.local()
	for {
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(64 + rand.IntN(128)), byte(rand.IntN(256)), 0}), 24)
		if !p.Contains(home) {
			return p
		}
	}
}

// Check asks the router again.
func (m *Manager) Check(ctx context.Context) { m.refresh(ctx, true) }

// PortOpened notes that the user opened the port, and finds the home's
// address if the router does not tell it.
func (m *Manager) PortOpened(ctx context.Context) error {
	if err := m.store.Update(func(c *config.Config) { c.VPN.PortOpened = true }); err != nil {
		return err
	}
	c := m.store.Get().VPN
	m.mu.Lock()
	known := m.endpoint(c) != ""
	m.mu.Unlock()
	if known {
		return nil
	}
	return m.askPublic(ctx)
}

// SetHost sets the home's domain name or address, "" to go by what the router
// says.
func (m *Manager) SetHost(h string) error {
	h = strings.TrimSpace(h)
	if h != "" && !validHost(h) {
		return ErrHost
	}
	return m.store.Update(func(c *config.Config) { c.VPN.Host = h })
}

func validHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return router.Public(a)
	}
	top := h[strings.LastIndex(h, ".")+1:]
	if len(h) > 253 || top == h || strings.Trim(top, "0123456789") == "" {
		return false
	}
	for label := range strings.SplitSeq(h, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			return false
		}
	}
	return true
}

// AddPhone lets a phone in and returns what WireGuard's app on it has to
// load. The phone's private key is in there only: it cannot be shown again.
func (m *Manager) AddPhone(name string) (id int, conf string, err error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return 0, "", ErrName
	}
	m.guests.Lock()
	defer m.guests.Unlock()
	phones := m.store.Get().VPN.Phones
	if len(phones) >= maxPhones {
		return 0, "", ErrTooMany
	}
	id = 2
	for slices.ContainsFunc(phones, func(p config.VPNPhone) bool { return p.ID == id }) {
		id++
	}
	conf, err = m.letIn(config.VPNPhone{ID: id, Name: name})
	return id, conf, err
}

// RenewPhone gives a phone a new key and the present addresses. What it had
// no longer works.
func (m *Manager) RenewPhone(id int) (conf string, err error) {
	m.guests.Lock()
	defer m.guests.Unlock()
	p, err := m.phone(id)
	if err != nil {
		return "", err
	}
	return m.letIn(config.VPNPhone{ID: id, Name: p.Name, LastSeen: p.LastSeen})
}

func (m *Manager) phone(id int) (config.VPNPhone, error) {
	phones := m.store.Get().VPN.Phones
	i := slices.IndexFunc(phones, func(p config.VPNPhone) bool { return p.ID == id })
	if i < 0 {
		return config.VPNPhone{}, ErrNoPhone
	}
	return phones[i], nil
}

// letIn draws p's key, saves it in place of the phone with the same id, and
// tells the tunnel. Called with guests held.
func (m *Manager) letIn(p config.VPNPhone) (string, error) {
	c := m.store.Get().VPN
	camera, err := m.local()
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	up := m.tun != nil
	p.Endpoint, p.Camera = m.endpoint(c), camera.String()
	m.mu.Unlock()
	if !up || p.Endpoint == "" {
		return "", ErrNotReady
	}
	network, err := netip.ParsePrefix(c.Network)
	if err != nil {
		return "", err
	}
	server, err := publicKey(c.PrivateKey)
	if err != nil {
		return "", err
	}
	private, public, err := newKeys()
	if err != nil {
		return "", err
	}
	p.PublicKey = public
	if err := m.replace(p.ID, &p); err != nil {
		return "", err
	}
	// The camera keeps its address of home, for the same bookmark to work
	// everywhere, and even through a Wi-Fi that uses the same addresses: one
	// address goes before a whole network.
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s/32

[Peer]
PublicKey = %s
AllowedIPs = %s/32, %s/32
Endpoint = %s
`, private, host(network, p.ID), server, camera, host(network, 1), p.Endpoint), nil
}

// RemovePhone shuts a phone out at once.
func (m *Manager) RemovePhone(id int) error {
	m.guests.Lock()
	defer m.guests.Unlock()
	if _, err := m.phone(id); err != nil {
		return err
	}
	return m.replace(id, nil)
}

// replace puts p in place of phone id, nil for none, in the tunnel and the
// configuration. The tunnel comes first: a phone taken out must be, even if the
// card is full.
func (m *Manager) replace(id int, p *config.VPNPhone) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	conf := ""
	if old, err := m.phone(id); err == nil {
		if conf, err = removal(old); err != nil {
			return err
		}
	}
	if p != nil {
		network, err := netip.ParsePrefix(m.store.Get().VPN.Network)
		if err != nil {
			return err
		}
		add, err := addition(*p, network)
		if err != nil {
			return err
		}
		conf += add
	}
	if m.tun != nil {
		if err := m.tun.Set(conf); err != nil {
			return err
		}
	}
	return m.store.Update(func(c *config.Config) {
		c.VPN.Phones = slices.DeleteFunc(c.VPN.Phones, func(q config.VPNPhone) bool { return q.ID == id })
		if p != nil {
			c.VPN.Phones = append(c.VPN.Phones, *p)
			slices.SortFunc(c.VPN.Phones, func(a, b config.VPNPhone) int { return a.ID - b.ID })
		}
	})
}
