// Package sdcard prepares a Qiara camera's SD card for OpenQiara: what
// scripts/sd_setup*.sh do with debugfs and mke2fs, in Go, so that one
// installer runs on every OS (#95).
//
// It works on a path: an image of the card, or the card's raw device, which
// opening is the caller's business (rights, unmounting).
package sdcard

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/ext4"
)

// The card holds the rootfs, /data and /media, in this order.
const (
	rootfsPart = 1
	dataPart   = 2
	rcSPath    = "etc/init.d/rcS.real" // go-diskfs paths: no leading /
)

// Install is what goes on the card.
type Install struct {
	Daemon    []byte // openqiarad, built for the camera (32-bit ARM)
	BootSh    []byte // scripts/camera_boot.sh, which becomes /data/boot.sh
	WifiSSID  string
	WifiPass  string
	SSHPubKey []byte // without it, nobody can log into the camera
}

func (in Install) validate() error {
	f, err := elf.NewFile(bytes.NewReader(in.Daemon))
	if err != nil || f.Machine != elf.EM_ARM {
		return errors.New("openqiarad: not a binary for the camera (32-bit ARM)")
	}
	if len(in.BootSh) == 0 {
		return errors.New("boot.sh missing")
	}
	if in.WifiSSID == "" || in.WifiPass == "" {
		return errors.New("Wi-Fi network and password required")
	}
	// The camera reads the Wi-Fi files line by line: a line break would cut
	// them in silence.
	if strings.ContainsAny(in.WifiSSID+in.WifiPass, "\r\n") {
		return errors.New("Wi-Fi network or password with a line break")
	}
	if len(bytes.TrimSpace(in.SSHPubKey)) == 0 {
		return errors.New("SSH public key required: without it, nobody can log into the camera")
	}
	return nil
}

// Prepare installs OpenQiara on the card at path: patches the rootfs's boot
// script, recreates /data with the install's files, then reads them back.
// Running it again on a prepared card is safe.
func Prepare(path string, in Install) (err error) {
	if err := in.validate(); err != nil {
		return err
	}
	d, err := diskfs.Open(path, diskfs.WithOpenMode(diskfs.ReadWrite))
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	// Closing flushes the writes to the card: its error is the install's.
	defer func() {
		if cerr := d.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("close %s: %w", path, cerr)
		}
	}()

	if err := patchRootfs(d); err != nil {
		return err
	}
	if err := writeData(d, in); err != nil {
		return err
	}
	return verify(d, in)
}

// patchRootfs applies PatchRcS to the rootfs's boot script, which also
// tells a Qiara card from any other.
func patchRootfs(d *disk.Disk) error {
	if !hasPartitions(d, 3) {
		return errors.New("not a Qiara camera card: 3 partitions expected")
	}
	fs, err := d.GetFilesystem(rootfsPart)
	if err != nil {
		return fmt.Errorf("not a Qiara camera card: rootfs unreadable: %w", err)
	}
	rc, err := fs.ReadFile(rcSPath)
	if err != nil {
		return fmt.Errorf("not a Qiara camera card: /%s missing", rcSPath)
	}
	patched, changed := PatchRcS(rc)
	if !changed {
		return nil
	}
	return put(fs, rcSPath, patched, 0o755)
}

// hasPartitions tells whether the card has at least n partitions; an MBR
// table lists its 4 slots, empty or not.
func hasPartitions(d *disk.Disk, n int) bool {
	t, err := d.GetPartitionTable()
	if err != nil {
		return false
	}
	for _, p := range t.GetPartitions() {
		if p.GetSize() > 0 {
			n--
		}
	}
	return n <= 0
}

// autostart starts OpenQiara at boot, as sd_setup.sh adds it.
const autostart = "\n\n# === OpenQiara autostart (added by sd_setup) ===\n" +
	"[ -x /data/boot.sh ] && /data/boot.sh >> /data/boot_debug.log 2>&1 &\n"

// PatchRcS patches the camera's boot script, and tells whether it changed:
//   - keep the journal on /data: the stock script strips it at each boot,
//     and a power cut then lets e2fsck -y gut the partition. Also drops
//     e2fsck's -c, a badblocks scan that wears the card at each boot.
//   - start OpenQiara at boot.
func PatchRcS(rc []byte) ([]byte, bool) {
	s := string(rc)
	s = strings.ReplaceAll(s, "tune2fs -O ^has_journal", "tune2fs -O has_journal")
	s = strings.ReplaceAll(s, "e2fsck -c -y -f /dev/mmcblk0p2", "e2fsck -y -f /dev/mmcblk0p2")
	if !strings.Contains(s, "OpenQiara autostart") {
		s += autostart
	}
	return []byte(s), s != string(rc)
}

// files is what /data holds, with each file's mode.
func (in Install) files() []struct {
	name string
	data []byte
	mode os.FileMode
} {
	return []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"openqiarad", in.Daemon, 0o755},
		{"boot.sh", in.BootSh, 0o755},
		{"wifi_ssid", []byte(in.WifiSSID), 0o644},
		{"wifi_pass", []byte(in.WifiPass), 0o644},
		// Without it, the radio chip starts as a router and the radio is
		// dead.
		{"bridge", nil, 0o644},
		{"ssh_authorized_keys", in.SSHPubKey, 0o644},
	}
}

// writeData recreates /data, as sd_setup.sh does with mke2fs: 4 KiB blocks
// for the daemon binary, few inodes, and a journal so that a power cut does
// not wipe the partition.
func writeData(d *disk.Disk, in Install) error {
	p, err := d.GetPartition(dataPart)
	if err != nil {
		return fmt.Errorf("/data partition: %w", err)
	}
	fs, err := ext4.Create(d.Backend, p.GetSize(), p.GetStart(), d.LogicalBlocksize,
		&ext4.Params{SectorsPerBlock: uint8(4096 / d.LogicalBlocksize), InodeCount: 128,
			// Room to grow the fs needs backup groups, which 20 MB in 4 KiB
			// blocks does not have; /data never grows.
			Features: []ext4.FeatureOpt{ext4.WithFeatureReservedGDTBlocksForExpansion(false)}})
	if err != nil {
		return fmt.Errorf("format /data: %w", err)
	}
	for _, f := range in.files() {
		if err := put(fs, f.name, f.data, f.mode); err != nil {
			return err
		}
	}
	return nil
}

// verify reads the install back from the card.
func verify(d *disk.Disk, in Install) error {
	fs, err := d.GetFilesystem(dataPart)
	if err != nil {
		return fmt.Errorf("verify /data: %w", err)
	}
	for _, f := range in.files() {
		got, err := fs.ReadFile(f.name)
		if err != nil || !bytes.Equal(got, f.data) {
			return fmt.Errorf("verify /data/%s: content differs", f.name)
		}
		if st, err := fs.Stat(f.name); err != nil || st.Mode().Perm() != f.mode {
			return fmt.Errorf("verify /data/%s: mode differs", f.name)
		}
	}
	return nil
}

// put writes the file name (no leading /). go-diskfs fails to rewrite an
// existing file in place, so it is removed first; its OpenFile wants a
// leading /, its other methods none.
func put(fs filesystem.FileSystem, name string, data []byte, mode os.FileMode) error {
	path := "/" + name
	_ = fs.Remove(path)
	f, err := fs.OpenFile(path, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := fs.Chmod(name, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	return nil
}

// Backup copies the card at src to the image dst, reporting the bytes done
// so far. The card holds the only copy of the camera's keys: it is saved
// before anything is written.
func Backup(dst, src string, progress func(done int64)) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, io.TeeReader(in, &counter{report: progress})); err != nil {
		_ = out.Close()
		return fmt.Errorf("backup: %w", err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("backup: %w", err)
	}
	return out.Close()
}

// counter reports the bytes written through it so far.
type counter struct {
	done   int64
	report func(int64)
}

func (c *counter) Write(b []byte) (int, error) {
	c.done += int64(len(b))
	if c.report != nil {
		c.report(c.done)
	}
	return len(b), nil
}
