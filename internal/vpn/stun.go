package vpn

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"time"
)

// stunServer tells who asks what address they come from (RFC 8489). The only
// one asked anything, and only when the router says nothing and the user goes
// on without it.
const stunServer = "stun.cloudflare.com:3478"

const stunCookie = 0x2112a442

// publicAddress asks server for this home's address on the Internet.
func publicAddress(ctx context.Context, server string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "udp4", server)
	if err != nil {
		return netip.Addr{}, err
	}
	defer func() { _ = c.Close() }()
	ask := make([]byte, 20)
	binary.BigEndian.PutUint16(ask, 1) // binding request, no attribute
	binary.BigEndian.PutUint32(ask[4:], stunCookie)
	_, _ = rand.Read(ask[8:])
	buf := make([]byte, 1024)
	for ctx.Err() == nil { // UDP: it may get lost
		if _, err := c.Write(ask); err != nil {
			return netip.Addr{}, err
		}
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := c.Read(buf)
		if err != nil {
			continue
		}
		if a, ok := stunAddress(buf[:n], ask[8:20]); ok {
			return a, nil
		}
	}
	return netip.Addr{}, errors.New("vpn: the home's address was not found")
}

// stunAddress reads the address in the answer to request id.
func stunAddress(b, id []byte) (netip.Addr, bool) {
	if len(b) < 20 || binary.BigEndian.Uint16(b) != 0x0101 || string(b[8:20]) != string(id) {
		return netip.Addr{}, false
	}
	for b = b[20:]; len(b) >= 4; {
		kind, n := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		if len(b) < 4+n {
			break
		}
		if v := b[4 : 4+n]; kind == 0x0020 && n >= 8 && v[1] == 1 { // XOR-MAPPED-ADDRESS, IPv4
			var a [4]byte
			binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(v[4:])^stunCookie)
			return netip.AddrFrom4(a), true
		}
		b = b[min(len(b), 4+(n+3)&^3):]
	}
	return netip.Addr{}, false
}
