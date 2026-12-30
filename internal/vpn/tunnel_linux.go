package vpn

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

const (
	ifName = "oqvpn"
	mtu    = 1420 // WireGuard's own default: what is left of 1500 over IPv6
)

type wireguard struct{ dev *device.Device }

// chain holds the rules for what comes from phones: one jump, first of INPUT,
// for no rule added by the user to come between them.
const chain = "OQVPN"

func firewall(ports []int) [][]string {
	rules := [][]string{{"-N", chain}}
	for _, p := range ports {
		rules = append(rules, []string{"-A", chain, "-p", "tcp", "--dport", strconv.Itoa(p), "-j", "ACCEPT"})
	}
	return append(rules, []string{"-A", chain, "-j", "DROP"},
		[]string{"-I", "INPUT", "1", "-i", ifName, "-j", chain},
		[]string{"-I", "FORWARD", "1", "-i", ifName, "-j", "DROP"})
}

func unwall() {
	for _, r := range [][]string{{"-D", "INPUT", "-i", ifName, "-j", chain}, {"-D", "FORWARD", "-i", ifName, "-j", "DROP"}, {"-F", chain}, {"-X", chain}} {
		_ = run("iptables", r...) // what is not there is no trouble
	}
}

// open brings WireGuard up on its own interface, where phones reach ports of
// this camera, over TCP, and nothing else: the rest of the home stays out of
// reach, were the kernel to forward packets (ip_forward, off).
func open(address netip.Addr, ports []int, log *slog.Logger) (tunnel, error) {
	t, err := tun.CreateTUN(ifName, mtu)
	if err != nil {
		return nil, err
	}
	unwall() // left by a previous run
	w := &wireguard{dev: device.NewDevice(t, conn.NewDefaultBind(), &device.Logger{
		Verbosef: device.DiscardLogf,
		Errorf:   func(format string, args ...any) { log.Warn("vpn: " + fmt.Sprintf(format, args...)) },
	})}
	for _, r := range firewall(ports) {
		if err := run("iptables", r...); err != nil {
			w.Close()
			return nil, err
		}
	}
	for _, args := range [][]string{{"addr", "add", address.String() + "/24", "dev", ifName}, {"link", "set", ifName, "up"}} {
		if err := run("ip", args...); err != nil {
			w.Close()
			return nil, err
		}
	}
	return w, nil
}

func (w *wireguard) Set(conf string) error {
	if err := w.dev.IpcSet(conf); err != nil {
		return err
	}
	return w.dev.Up()
}

func (w *wireguard) Get() (string, error) { return w.dev.IpcGet() }

func (w *wireguard) Close() {
	w.dev.Close()
	unwall()
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
