package mdns

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// TestWaitIPs: the address that comes after the start is waited for.
func TestWaitIPs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		collect := func() []net.IP {
			if time.Since(start) < 30*time.Second {
				return nil
			}
			return []net.IP{net.IPv4(192, 168, 1, 30)}
		}
		if ips := waitIPs(t.Context(), collect); len(ips) != 1 {
			t.Errorf("addresses %v, want one", ips)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if ips := waitIPs(ctx, func() []net.IP { return nil }); ips != nil {
			t.Errorf("stopped, addresses %v", ips)
		}
	})
}
