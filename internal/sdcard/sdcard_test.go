package sdcard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/partition/mbr"
)

// A boot script with the stock lines the patch touches.
const stockRcS = "#!/bin/sh\ntune2fs -O ^has_journal /dev/mmcblk0p2\ne2fsck -c -y -f /dev/mmcblk0p2\nmount /dev/mmcblk0p2 /data\n"

const mib = 1 << 20

// fakeCard builds a card image shaped like a Qiara one: rootfs with the boot
// script, a 20 MiB /data, /media. With parts < 3, any other card.
func fakeCard(t *testing.T, parts int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "card.img")
	d, err := diskfs.Create(path, 64*mib, diskfs.SectorSizeDefault)
	if err != nil {
		t.Fatal(err)
	}
	table := &mbr.Table{LogicalSectorSize: 512, PhysicalSectorSize: 512}
	start := uint32(mib / 512)
	for i, size := range []uint32{24, 20, 16}[:parts] {
		table.Partitions = append(table.Partitions, &mbr.Partition{Index: i + 1, Type: mbr.Linux, Start: start, Size: size * mib / 512})
		start += size * mib / 512
	}
	if err := d.Partition(table); err != nil {
		t.Fatal(err)
	}
	fs, err := d.CreateFilesystem(disk.FilesystemSpec{Partition: 1, FSType: filesystem.TypeExt4})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"etc", "etc/init.d"} {
		if err := fs.Mkdir(dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := put(fs, rcSPath, []byte(stockRcS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// rawDevice stands for a raw device on macOS or Windows: it refuses any
// access not aligned on its sectors.
type rawDevice struct{ f *os.File }

func (r rawDevice) check(b []byte, off int64) error {
	if off%4096 != 0 || len(b)%4096 != 0 {
		return fmt.Errorf("unaligned access: %d bytes at %d", len(b), off)
	}
	return nil
}

func (r rawDevice) ReadAt(b []byte, off int64) (int, error) {
	if err := r.check(b, off); err != nil {
		return 0, err
	}
	return r.f.ReadAt(b, off)
}

func (r rawDevice) WriteAt(b []byte, off int64) (int, error) {
	if err := r.check(b, off); err != nil {
		return 0, err
	}
	return r.f.WriteAt(b, off)
}

// prepare runs Prepare on the card image at path, as on a raw device.
func prepare(t *testing.T, path string, in Install) error {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return Prepare(rawDevice{f}, in)
}

// armELF is the smallest file debug/elf reads as a 32-bit ARM binary.
func armELF(size int) []byte {
	h := make([]byte, 52)
	copy(h, "\x7fELF\x01\x01\x01")
	binary.LittleEndian.PutUint16(h[16:], 2)  // executable
	binary.LittleEndian.PutUint16(h[18:], 40) // ARM
	binary.LittleEndian.PutUint32(h[20:], 1)  // version
	binary.LittleEndian.PutUint16(h[40:], 52) // header size
	return append(h, bytes.Repeat([]byte{0xab}, size)...)
}

func install() Install {
	return Install{
		Daemon:    armELF(300_000),
		BootSh:    []byte("#!/bin/sh\necho boot\n"),
		WifiSSID:  `Mon "Wi-Fi" é`,
		WifiPass:  `p@ss $word\`,
		SSHPubKey: []byte("ssh-ed25519 AAAA test\n"),
	}
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestPrepare(t *testing.T) {
	path := fakeCard(t, 3)
	in := install()
	if err := prepare(t, path, in); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// A card from a camera Qiara ran: /data holds fbxhome's state, kept,
	// and its log, not kept.
	putData(t, path, map[string]string{"fbxhome.xml.3": `<state counter="7"/>`, "fbxhome.log": "log",
		"openqiara.json": `{"camera_id":"salon"}`, "homekit/keypair": "kp", "wifi_ssid": "OldWifi"})
	// Twice: the boot script keeps a single autostart, /data is rewritten.
	if err := prepare(t, path, in); err != nil {
		t.Fatalf("Prepare again: %v", err)
	}

	d, err := diskfs.Open(path, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	root, err := d.GetFilesystem(1)
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := root.ReadFile(rcSPath)
	want, _ := patchRcS([]byte(stockRcS))
	if !bytes.Equal(rc, want) || strings.Count(string(rc), "OpenQiara autostart") != 1 {
		t.Errorf("boot script:\n%s", rc)
	}
	data, err := d.GetFilesystem(2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := data.ReadFile("fbxhome.log"); err == nil {
		t.Error("/data/fbxhome.log kept")
	}
	for _, df := range append(in.files(),
		dataFile{"fbxhome.xml.3", []byte(`<state counter="7"/>`), 0o644},
		dataFile{"openqiara.json", []byte(`{"camera_id":"salon"}`), 0o600},
		dataFile{"homekit/keypair", []byte("kp"), 0o640}) {
		got, err := data.ReadFile(df.name)
		st, serr := data.Stat(df.name)
		if err != nil || serr != nil || !bytes.Equal(got, df.data) || st.Mode().Perm() != df.mode {
			t.Errorf("/data/%s: %q %v %v mode %v", df.name, got, err, serr, st.Mode())
		}
	}
}

func TestFilesSatellite(t *testing.T) {
	for _, sat := range []bool{false, true} {
		in := install()
		in.Satellite = sat
		var names []string
		for _, df := range in.files() {
			names = append(names, df.name)
		}
		if !slices.Contains(names, "bridge") || slices.Contains(names, "satellite") != sat {
			t.Errorf("satellite %v: %v", sat, names)
		}
	}
}

// putData writes files to the card's /data.
func putData(t *testing.T, path string, files map[string]string) {
	t.Helper()
	d, err := diskfs.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	fs, err := d.GetFilesystem(2)
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]os.FileMode{"openqiara.json": 0o600, "homekit/keypair": 0o640}
	for name, data := range files {
		if dir := filepath.Dir(name); dir != "." {
			_ = fs.Mkdir(dir)
		}
		mode := modes[name]
		if mode == 0 {
			mode = 0o644
		}
		if err := put(fs, name, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPatchRcS(t *testing.T) {
	got, changed := patchRcS([]byte(stockRcS))
	s := string(got)
	if !changed || strings.Contains(s, "^has_journal") || strings.Contains(s, "e2fsck -c") ||
		!strings.Contains(s, "tune2fs -O has_journal") || !strings.Contains(s, "[ -x /data/boot.sh ] && /data/boot.sh") {
		t.Errorf("patched:\n%s", s)
	}
	if again, changed := patchRcS(got); changed || !bytes.Equal(again, got) {
		t.Error("patching a patched script changed it")
	}
}

// Whatever Prepare refuses, it refuses before touching the card.
func TestPrepareRefuses(t *testing.T) {
	for name, mutate := range map[string]func(*Install){
		"x86 daemon":         func(in *Install) { in.Daemon[18] = 62 },
		"no ssh key":         func(in *Install) { in.SSHPubKey = []byte(" \n") },
		"private ssh key":    func(in *Install) { in.SSHPubKey = []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n") },
		"line break ssid":    func(in *Install) { in.WifiSSID = "a\nb" },
		"no wifi password":   func(in *Install) { in.WifiPass = "" },
		"daemon beyond data": func(in *Install) { in.Daemon = armELF(17 * mib) },
	} {
		path := fakeCard(t, 3)
		before := hashFile(t, path)
		in := install()
		mutate(&in)
		if err := prepare(t, path, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if hashFile(t, path) != before {
			t.Errorf("%s: card changed", name)
		}
	}

	if err := prepare(t, fakeCard(t, 2), install()); !errors.Is(err, ErrNotQiara) {
		t.Errorf("2-partition card: %v", err)
	}

}

func TestBackup(t *testing.T) {
	src := fakeCard(t, 3)
	card, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = card.Close() }()
	dst := filepath.Join(t.TempDir(), "backup.img")
	var done, total int64
	if err := Backup(context.Background(), dst, rawDevice{card}, 64*mib, func(d, t int64) { done, total = d, t }); err != nil {
		t.Fatal(err)
	}
	if hashFile(t, dst) != hashFile(t, src) || done != 64*mib || total != 64*mib {
		t.Errorf("backup differs or progress %d/%d", done, total)
	}
	if err := Backup(context.Background(), dst, card, 64*mib, nil); err == nil {
		t.Error("backup overwrote an existing file")
	}

	// Cut short: no image, not even a partial one.
	for name, run := range map[string]func(string) error{
		"cancelled": func(dst string) error {
			ctx, cancel := context.WithCancel(context.Background())
			return Backup(ctx, dst, card, 64*mib, func(d, _ int64) {
				if d >= 8*mib {
					cancel()
				}
			})
		},
		"read error": func(dst string) error { return Backup(context.Background(), dst, card, 65*mib, nil) },
	} {
		dst := filepath.Join(t.TempDir(), "backup.img")
		if err := run(dst); err == nil {
			t.Errorf("%s: no error", name)
		}
		if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 0 {
			t.Errorf("%s: left %v", name, entries)
		}
	}
}

// TestE2fsck has e2fsprogs check both filesystems Prepare wrote: go-diskfs
// writes ext4 itself, a bug there would only show on the camera. Required
// in CI, skipped elsewhere without e2fsprogs.
func TestE2fsck(t *testing.T) {
	e2fsck := e2fsckPath(t)
	if e2fsck == "" {
		t.Skip("e2fsck not installed")
	}
	path := fakeCard(t, 3)
	if err := prepare(t, path, install()); err != nil {
		t.Fatal(err)
	}
	img, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []partition{{mib, 24 * mib}, {25 * mib, 20 * mib}} {
		part := filepath.Join(t.TempDir(), "part.img")
		if err := os.WriteFile(part, img[p.start:p.start+p.size], 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(e2fsck, "-fn", part).CombinedOutput(); err != nil {
			t.Errorf("partition %d: e2fsck: %v\n%s", i+1, err, out)
		}
	}
}

// e2fsckPath finds e2fsck: required in CI, "" elsewhere without e2fsprogs.
func e2fsckPath(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("e2fsck"); err == nil {
		return p
	}
	if p := "/opt/homebrew/opt/e2fsprogs/sbin/e2fsck"; fileExists(p) {
		return p
	}
	if os.Getenv("CI") != "" {
		t.Fatal("e2fsck required in CI")
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
