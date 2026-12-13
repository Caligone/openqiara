package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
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

// grantAccess unmounts the card and gives its raw device to the user, after
// macOS asks for an admin password: the app itself never runs as root.
// macOS gives the device back to root when the card is reinserted.
func grantAccess(c card) error {
	if !diskID.MatchString(c.ID) {
		return errors.New("carte inconnue")
	}
	script := fmt.Sprintf(`do shell script "/usr/sbin/diskutil unmountDisk /dev/%s && /usr/sbin/chown %d /dev/r%s" `+
		`with prompt "L'installateur OpenQiara a besoin de lire et d'écrire la carte." with administrator privileges`,
		c.ID, os.Getuid(), c.ID)
	if out, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput(); err != nil {
		if strings.Contains(string(out), "-128") {
			return errors.New("accès à la carte refusé")
		}
		return fmt.Errorf("accès à la carte : %s", strings.TrimSpace(string(out)))
	}
	return nil
}
