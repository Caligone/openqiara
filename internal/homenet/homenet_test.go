package homenet

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func TestContains(t *testing.T) {
	_, lan, _ := net.ParseCIDR("2001:db8:1:2::/64")
	interfaceAddrs = func() ([]net.Addr, error) { return []net.Addr{lan}, nil }
	t.Cleanup(func() { interfaceAddrs = net.InterfaceAddrs })
	for remote, want := range map[string]bool{
		"127.0.0.1:1":             true,
		"[::1]:1":                 true,
		"192.168.1.20:1":          true,
		"172.20.0.3:1":            true,
		"[::ffff:192.168.1.20]:1": true,
		"[fe80::1%ssv0]:1":        true,
		"[fd00::1]:1":             true,
		"100.100.1.2:1":           true, // Tailscale
		"[2001:db8:1:2::20]:1":    true, // public, but on the camera's network
		"[2001:db8:1:3::20]:1":    false,
		"203.0.113.5:1":           false,
		"[::ffff:203.0.113.5]:1":  false,
		"100.128.0.1:1":           false,
		"":                        false,
		"openqiara.local:1":       false,
	} {
		if got := Contains(remote); got != want {
			t.Errorf("%q: %v, want %v", remote, got, want)
		}
	}
}

type conn struct {
	net.Conn
	remote string
	closed bool
}

func (c *conn) RemoteAddr() net.Addr { a, _ := net.ResolveTCPAddr("tcp", c.remote); return a }
func (c *conn) Close() error         { c.closed = true; return nil }

type conns struct {
	net.Listener
	next []*conn
}

func (l *conns) Accept() (net.Conn, error) {
	if len(l.next) == 0 {
		return nil, net.ErrClosed
	}
	c := l.next[0]
	l.next = l.next[1:]
	return c, nil
}

func TestListenerClosesOutsiders(t *testing.T) {
	out, in := &conn{remote: "203.0.113.5:1"}, &conn{remote: "192.168.1.20:1"}
	l := &listener{Listener: &conns{next: []*conn{out, in}}, log: slog.New(slog.DiscardHandler)}
	if c, err := l.Accept(); err != nil || c != in {
		t.Fatalf("accepted %v (%v), want the one from home", c, err)
	}
	if !out.closed || in.closed {
		t.Errorf("closed: outsider %v, home %v", out.closed, in.closed)
	}
	if _, err := l.Accept(); err != net.ErrClosed {
		t.Errorf("error %v, want the listener's", err)
	}
}

func TestListenServesHome(t *testing.T) {
	ln, err := Listen(slog.New(slog.DiscardHandler))("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_, _ = c.Write([]byte("ok"))
			_ = c.Close()
		}
	}()
	c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if b, _ := io.ReadAll(c); string(b) != "ok" {
		t.Errorf("got %q", b)
	}
}
