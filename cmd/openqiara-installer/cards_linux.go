package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// cardDisk is what a card reader's disk is called: sda, mmcblk0.
var cardDisk = regexp.MustCompile(`^(sd[a-z]+|mmcblk\d+)$`)

// systemCards lists the removable USB disks, the card readers among them,
// and the card in a built-in SD reader.
func systemCards(bool) ([]card, error) { return listCards("/sys/block") }

func listCards(sysBlock string) ([]card, error) {
	entries, err := os.ReadDir(sysBlock)
	if err != nil {
		return nil, fmt.Errorf("liste des disques : %w", err)
	}
	var cards []card
	for _, e := range entries {
		id := e.Name()
		if !cardDisk.MatchString(id) {
			continue
		}
		attr := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(sysBlock, id, name))
			return strings.TrimSpace(string(b))
		}
		c := card{ID: id, path: "/dev/" + id}
		if strings.HasPrefix(id, "mmcblk") {
			if attr("device/type") != "SD" {
				continue // eMMC: the computer's own disk
			}
			c.Name = "Lecteur de carte intégré"
		} else {
			// The link goes through the USB controller for a USB disk.
			link, _ := filepath.EvalSymlinks(filepath.Join(sysBlock, id))
			if attr("removable") != "1" || !strings.Contains(link, "/usb") {
				continue
			}
			c.Name = strings.TrimSpace(attr("device/vendor") + " " + attr("device/model"))
		}
		if c.Name == "" {
			c.Name = id
		}
		// Always in 512-byte sectors; 0 for a reader without a card.
		sectors, _ := strconv.ParseInt(attr("size"), 10, 64)
		if c.Size = sectors * 512; c.Size > 0 {
			cards = append(cards, c)
		}
	}
	return cards, nil
}

// mountedParts returns the partitions of disk id that mounts, in the format
// of /proc/self/mounts, holds. Each is there once.
func mountedParts(mounts, id string) []string {
	part := regexp.MustCompile(`^/dev/` + regexp.QuoteMeta(id) + `(p?\d+)?$`)
	var parts []string
	for _, line := range strings.Split(mounts, "\n") {
		dev, _, _ := strings.Cut(line, " ")
		if part.MatchString(dev) && !slices.Contains(parts, dev) {
			parts = append(parts, dev)
		}
	}
	return parts
}

// unmountCard unmounts what the desktop mounted when the card went in.
func unmountCard(id string) error {
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return err
	}
	for _, p := range mountedParts(string(mounts), id) {
		if out, err := exec.Command("udisksctl", "unmount", "-b", p).CombinedOutput(); err != nil {
			return fmt.Errorf("la carte est utilisée par une autre application, "+
				"le gestionnaire de fichiers par exemple : fermez ses fenêtres et réessayez (%s)",
				strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// ejectCard ejects the card, once installed: it can be pulled out. The
// kernel reads the partitions again when the written device is closed, and
// the desktop may then mount them again.
func ejectCard(c card) error {
	if !cardDisk.MatchString(c.ID) {
		return errors.New("carte inconnue")
	}
	time.Sleep(2 * time.Second)
	if err := unmountCard(c.ID); err != nil {
		return err
	}
	return exec.Command("eject", c.path).Run()
}

// openCard unmounts the card and opens its device for reading and writing.
// pkexec asks for a password, and lets the user open this one device: the
// app itself never runs as root, and the right goes with the device when
// the card reader is unplugged.
func openCard(c card) (*os.File, error) {
	if !cardDisk.MatchString(c.ID) {
		return nil, errors.New("carte inconnue")
	}
	if err := unmountCard(c.ID); err != nil {
		return nil, err
	}
	f, err := openExclusive(c.path)
	if !errors.Is(err, os.ErrPermission) {
		return f, err
	}
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		return nil, errors.New("setfacl est introuvable : installez le paquet acl")
	}
	acl := fmt.Sprintf("u:%d:rw", os.Getuid())
	if out, err := exec.Command("pkexec", setfacl, "-m", acl, c.path).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("accès à la carte refusé : %s", strings.TrimSpace(string(out)))
	}
	return openExclusive(c.path)
}

// openExclusive opens a disk, and fails when any of its partitions is
// mounted: writing under a mounted file system would corrupt it.
func openExclusive(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_EXCL, 0)
	if errors.Is(err, syscall.EBUSY) {
		return nil, errors.New("la carte est encore utilisée par une autre application")
	}
	return f, err
}
