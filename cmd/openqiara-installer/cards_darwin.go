package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

var (
	diskLine = regexp.MustCompile(`(?m)^/dev/(disk\d+) \(([^)]*)\):`)
	diskID   = regexp.MustCompile(`^disk\d+$`)
	sizeLine = regexp.MustCompile(`Disk Size:.*\((\d+) Bytes\)`)
	nameLine = regexp.MustCompile(`Device / Media Name:\s*(.+)`)
	// A Mac's built-in SD reader is an internal disk, with removable media.
	builtinSD = regexp.MustCompile(`(?m)^\s*Protocol:\s*Secure Digital\s*$`)
	removable = regexp.MustCompile(`(?m)^\s*Removable Media:\s*Removable\s*$`)
)

// systemCards lists the external disks, the card readers among them, and
// the card in a built-in SD reader. With virtual, disk images too, to try
// the installer on an attached image.
func systemCards(virtual bool) ([]card, error) {
	out, err := exec.Command("/usr/sbin/diskutil", "list").Output()
	if err != nil {
		return nil, fmt.Errorf("liste des disques : %w", err)
	}
	var cards []card
	for _, m := range diskLine.FindAllStringSubmatch(string(out), -1) {
		id, kind := m[1], m[2]
		if kind != "external, physical" && kind != "internal, physical" && (!virtual || kind != "disk image") {
			continue
		}
		info, err := exec.Command("/usr/sbin/diskutil", "info", id).Output()
		if err != nil {
			continue
		}
		if kind == "internal, physical" && (!builtinSD.Match(info) || !removable.Match(info)) {
			continue // the Mac's own disk
		}
		c := card{ID: id, Name: id, path: "/dev/r" + id}
		if n := nameLine.FindSubmatch(info); n != nil {
			c.Name = strings.TrimSpace(string(n[1]))
		}
		if kind == "internal, physical" {
			c.Name = "Lecteur de carte du Mac"
		}
		if s := sizeLine.FindSubmatch(info); s != nil {
			c.Size, _ = strconv.ParseInt(string(s[1]), 10, 64)
		}
		if c.Size > 0 {
			cards = append(cards, c)
		}
	}
	return cards, nil
}

// ejectCard ejects the card, once installed: it can be pulled out.
func ejectCard(c card) error {
	if !diskID.MatchString(c.ID) {
		return errors.New("carte inconnue")
	}
	return exec.Command("/usr/sbin/diskutil", "eject", "/dev/"+c.ID).Run()
}

// openCard unmounts the card and opens its raw device for reading and
// writing. macOS's authopen asks for an admin password, opens the device
// and hands the open file over through a socket: the app itself never runs
// as root, and the device keeps its owner (root may not even change it, on
// a Mac's built-in reader).
func openCard(c card) (*os.File, error) {
	if !diskID.MatchString(c.ID) {
		return nil, errors.New("carte inconnue")
	}
	if out, err := exec.Command("/usr/sbin/diskutil", "unmountDisk", "/dev/"+c.ID).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("la carte est utilisée par une autre application : %s", strings.TrimSpace(string(out)))
	}
	return authOpen(c.path)
}

// authOpen opens path for reading and writing through authopen, which asks
// for an admin password when the user may not open it.
func authOpen(path string) (*os.File, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	ours, theirs := os.NewFile(uintptr(fds[0]), "authopen"), os.NewFile(uintptr(fds[1]), "authopen")
	defer func() { _ = ours.Close() }()
	cmd := exec.Command("/usr/libexec/authopen", "-stdoutpipe", "-o", strconv.Itoa(os.O_RDWR), path)
	cmd.Stdout = theirs
	err = cmd.Start()
	_ = theirs.Close()
	if err != nil {
		return nil, err
	}
	conn, err := net.FileConn(ours)
	if err != nil {
		_ = cmd.Wait()
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	// Its single message carries the open file, or nothing when the
	// password was refused.
	oob := make([]byte, syscall.CmsgSpace(4))
	_, oobn, _, _, rerr := conn.(*net.UnixConn).ReadMsgUnix(make([]byte, 64), oob)
	_ = cmd.Wait()
	if rerr == nil && oobn > 0 {
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil && len(msgs) > 0 {
			if fds, err := syscall.ParseUnixRights(&msgs[0]); err == nil && len(fds) > 0 {
				return os.NewFile(uintptr(fds[0]), path), nil
			}
		}
	}
	return nil, errors.New("accès à la carte refusé")
}
