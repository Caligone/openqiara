package vpn

import (
	"bufio"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/caligone/openqiara/internal/config"
)

// tunnel is WireGuard, up.
type tunnel interface {
	// Set takes WireGuard's configuration, Get tells it with each peer's
	// state, in its own text form (wireguard.com/xplatform).
	Set(conf string) error
	Get() (string, error)
	Close()
}

// newKeys draws a WireGuard key pair, in base64 as its app shows them.
func newKeys() (private, public string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// publicKey is that of a private one.
func publicKey(private string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(private)
	if err != nil {
		return "", err
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// keyHex is a key as WireGuard's configuration wants it.
func keyHex(b64 string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(b) != 32 {
		return "", fmt.Errorf("vpn: not a key")
	}
	return hex.EncodeToString(b), nil
}

// uapi is c for tunnel.Set, at its start.
func uapi(c config.VPNConfig, network netip.Prefix) (string, error) {
	private, err := keyHex(c.PrivateKey)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "private_key=%s\nlisten_port=%d\n", private, Port)
	for _, p := range c.Phones {
		one, err := addition(p, network)
		if err != nil {
			return "", err
		}
		b.WriteString(one)
	}
	return b.String(), nil
}

// addition is a phone's for tunnel.Set, on its own address only.
func addition(p config.VPNPhone, network netip.Prefix) (string, error) {
	public, err := keyHex(p.PublicKey)
	return "public_key=" + public + "\nreplace_allowed_ips=true\nallowed_ip=" + host(network, p.ID).String() + "/32\n", err
}

// removal is a phone's for tunnel.Set.
func removal(p config.VPNPhone) (string, error) {
	public, err := keyHex(p.PublicKey)
	return "public_key=" + public + "\nremove=true\n", err
}

// peer is a phone's state in the tunnel.
type peer struct {
	seen time.Time // its last handshake, every 2 min while it is used
	from netip.Addr
}

// peers reads tunnel.Get, by public key in base64.
func peers(state string) map[string]peer {
	all, key := map[string]peer{}, ""
	for s := bufio.NewScanner(strings.NewReader(state)); s.Scan(); {
		name, value, _ := strings.Cut(s.Text(), "=")
		p := all[key]
		switch name {
		case "public_key":
			b, _ := hex.DecodeString(value)
			key = base64.StdEncoding.EncodeToString(b)
			continue
		case "endpoint":
			if ap, err := netip.ParseAddrPort(value); err == nil {
				p.from = ap.Addr().Unmap()
			}
		case "last_handshake_time_sec":
			if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
				p.seen = time.Unix(n, 0)
			}
		default:
			continue
		}
		all[key] = p
	}
	return all
}

// host is the nth address of network.
func host(network netip.Prefix, n int) netip.Addr {
	a := network.Addr().As4()
	a[3] = byte(n)
	return netip.AddrFrom4(a)
}
