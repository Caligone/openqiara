// Package homenet tells the home network's addresses from the Internet's.
// The camera has no firewall for IPv6: a router that lets it through leaves
// the page and the video open to everybody.
package homenet

import (
	"log/slog"
	"net"
	"net/netip"
)

// tailnet is what Tailscale and the like give their machines (RFC 6598).
var tailnet = netip.MustParsePrefix("100.64.0.0/10")

// interfaceAddrs is replaced in tests.
var interfaceAddrs = net.InterfaceAddrs

// Contains tells whether remote, the "address:port" of a connection, is at
// home: the camera itself, a private or link-local address, a VPN's, or one of
// the camera's own networks, which is how a computer of the house shows up
// with its public IPv6 address. It reads the connection's address, never a
// header anybody can write.
func Contains(remote string) bool {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	a := ap.Addr().Unmap().WithZone("")
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || tailnet.Contains(a) {
		return true
	}
	addrs, err := interfaceAddrs()
	if err != nil {
		return false
	}
	for _, i := range addrs {
		if n, ok := i.(*net.IPNet); ok && n.Contains(a.AsSlice()) {
			return true
		}
	}
	return false
}

// Listen is net.Listen for the home network only: the other connections are
// closed as they come.
func Listen(log *slog.Logger) func(network, address string) (net.Listener, error) {
	return func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, address)
		if err != nil {
			return nil, err
		}
		return &listener{Listener: ln, log: log}, nil
	}
}

type listener struct {
	net.Listener
	log *slog.Logger
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || Contains(c.RemoteAddr().String()) {
			return c, err
		}
		// Debug: a scan from the Internet must not fill /data.
		l.log.Debug("connection from outside the home network closed", "remote", c.RemoteAddr())
		_ = c.Close()
	}
}
