package mdns

import (
	"context"
	"io"
	"log/slog"
	"net"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// rejoinEvery is how often the interface is looked at, and so how long the
// camera may go unseen once it is recreated.
const rejoinEvery = 10 * time.Second

// KeepJoined keeps the interface named name in the mDNS groups. The Wi-Fi
// driver reloads during the boot, more than once, and may later on: ssv0 is
// then another interface, in no group. Neither responder joins again, this
// package's nor HomeKit's, and both go deaf for good (#148).
//
// One socket of ours is enough for both: a group is joined by the interface,
// and Linux then hands its packets to every socket on the port, whichever
// joined (IP_MULTICAST_ALL, on by default).
//
// Runs until ctx is cancelled.
func KeepJoined(ctx context.Context, name string, logger *slog.Logger) {
	k := keeper{
		find: func() (*net.Interface, error) { return net.InterfaceByName(name) },
		join: join,
		log:  logger,
	}
	tick := time.NewTicker(rejoinEvery)
	defer tick.Stop()
	for {
		k.check()
		select {
		case <-ctx.Done():
			k.leave()
			return
		case <-tick.C:
		}
	}
}

// keeper holds the membership of one interface, known by its index: a
// recreated interface keeps its name, not its index.
type keeper struct {
	find func() (*net.Interface, error)
	join func(*net.Interface) (io.Closer, error)
	log  *slog.Logger

	index  int // joined, 0: none
	joined io.Closer
}

func (k *keeper) check() {
	iface, err := k.find()
	if err != nil || iface.Index == k.index {
		return // gone for now, or still the same
	}
	conn, err := k.join(iface)
	if err != nil {
		k.log.Warn("mDNS: joining the group failed, will retry", "interface", iface.Name, "index", iface.Index, "error", err)
		return
	}
	if k.index != 0 {
		k.log.Info("mDNS: interface recreated, group joined again", "interface", iface.Name, "index", iface.Index, "was", k.index)
	}
	k.leave()
	k.index, k.joined = iface.Index, conn
}

func (k *keeper) leave() {
	if k.joined != nil {
		_ = k.joined.Close()
		k.joined = nil
	}
}

// sockets are the memberships' own: nothing is read from them.
type sockets []io.Closer

func (s sockets) Close() error {
	for _, c := range s {
		_ = c.Close()
	}
	return nil
}

// join puts iface in the mDNS groups, until the result is closed. IPv6 may
// be off: only IPv4 has to work.
func join(iface *net.Interface) (io.Closer, error) {
	c4, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	if err := ipv4.NewPacketConn(c4).JoinGroup(iface, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251)}); err != nil {
		_ = c4.Close()
		return nil, err
	}
	c6, err := net.ListenUDP("udp6", nil)
	if err != nil {
		return sockets{c4}, nil
	}
	_ = ipv6.NewPacketConn(c6).JoinGroup(iface, &net.UDPAddr{IP: net.ParseIP("ff02::fb")})
	return sockets{c4, c6}, nil
}
