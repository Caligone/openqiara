package sdcard

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/partition/mbr"
)

// A boot script with the stock lines the patch touches.
const stockRcS = "#!/bin/sh\ntune2fs -O ^has_journal /dev/mmcblk0p2\ne2fsck -c -y -f /dev/mmcblk0p2\nmount /dev/mmcblk0p2 /data\n"

// fakeCard builds a card image shaped like a Qiara one: rootfs with the boot
// script, /data, /media. With parts < 3, any other card.
func fakeCard(t *testing.T, parts int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "card.img")
	const mib = 1 << 20 / 512 // sectors
	d, err := diskfs.Create(path, 64<<20, diskfs.SectorSizeDefault)
	if err != nil {
		t.Fatal(err)
	}
	table := &mbr.Table{LogicalSectorSize: 512, PhysicalSectorSize: 512}
	for i, size := range []uint32{24 * mib, 20 * mib, 16 * mib}[:parts] {
		start := uint32(mib)
		for _, p := range table.Partitions {
			start = p.Start + p.Size
		}
		table.Partitions = append(table.Partitions, &mbr.Partition{Index: i + 1, Type: mbr.Linux, Start: start, Size: size})
	}
	if err := d.Partition(table); err != nil {
		t.Fatal(err)
	}
	fs, err := d.CreateFilesystem(disk.FilesystemSpec{Partition: rootfsPart, FSType: filesystem.TypeExt4})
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

// armELF is the smallest file debug/elf reads as a 32-bit ARM binary.
func armELF() []byte {
	h := make([]byte, 52)
	copy(h, "\x7fELF\x01\x01\x01")
	binary.LittleEndian.PutUint16(h[16:], 2)  // executable
	binary.LittleEndian.PutUint16(h[18:], 40) // ARM
	binary.LittleEndian.PutUint32(h[20:], 1)  // version
	binary.LittleEndian.PutUint16(h[40:], 52) // header size
	return append(h, bytes.Repeat([]byte{0xab}, 300_000)...)
}

func install() Install {
	return Install{
		Daemon:    armELF(),
		BootSh:    []byte("#!/bin/sh\necho boot\n"),
		WifiSSID:  `Mon "Wi-Fi" é`,
		WifiPass:  `p@ss $word\`,
		SSHPubKey: []byte("ssh-ed25519 AAAA test\n"),
	}
}

func TestPrepare(t *testing.T) {
	path := fakeCard(t, 3)
	in := install()
	if err := Prepare(path, in); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// Twice: the boot script keeps a single autostart, /data is rewritten.
	if err := Prepare(path, in); err != nil {
		t.Fatalf("Prepare again: %v", err)
	}

	d, err := diskfs.Open(path, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	root, err := d.GetFilesystem(rootfsPart)
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := root.ReadFile(rcSPath)
	want, _ := PatchRcS([]byte(stockRcS))
	if !bytes.Equal(rc, want) || strings.Count(string(rc), "OpenQiara autostart") != 1 {
		t.Errorf("boot script:\n%s", rc)
	}
	data, err := d.GetFilesystem(dataPart)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := data.ReadFile("wifi_pass"); string(got) != in.WifiPass {
		t.Errorf("wifi_pass = %q, want %q", got, in.WifiPass)
	}
	if st, err := data.Stat("openqiarad"); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("openqiarad mode: %v %v", st, err)
	}
}

func TestPatchRcS(t *testing.T) {
	got, changed := PatchRcS([]byte(stockRcS))
	s := string(got)
	if !changed || strings.Contains(s, "^has_journal") || strings.Contains(s, "e2fsck -c") ||
		!strings.Contains(s, "tune2fs -O has_journal") || !strings.Contains(s, "[ -x /data/boot.sh ] && /data/boot.sh") {
		t.Errorf("patched:\n%s", s)
	}
	if again, changed := PatchRcS(got); changed || !bytes.Equal(again, got) {
		t.Error("patching a patched script changed it")
	}
}

func TestPrepareRefuses(t *testing.T) {
	path := fakeCard(t, 3)
	for name, mutate := range map[string]func(*Install){
		"x86 daemon":       func(in *Install) { in.Daemon[18] = 62 },
		"no ssh key":       func(in *Install) { in.SSHPubKey = []byte(" \n") },
		"line break ssid":  func(in *Install) { in.WifiSSID = "a\nb" },
		"no wifi password": func(in *Install) { in.WifiPass = "" },
	} {
		in := install()
		mutate(&in)
		if err := Prepare(path, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Prepare(fakeCard(t, 2), install()); err == nil || !strings.Contains(err.Error(), "not a Qiara") {
		t.Errorf("2-partition card: %v", err)
	}
}

func TestBackup(t *testing.T) {
	src := fakeCard(t, 3)
	dst := filepath.Join(t.TempDir(), "backup.img")
	var last int64
	if err := Backup(dst, src, func(done int64) { last = done }); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dst)
	if !bytes.Equal(a, b) || last != int64(len(a)) {
		t.Errorf("backup differs or progress %d != %d", last, len(a))
	}
	if err := Backup(dst, src, nil); err == nil {
		t.Error("backup overwrote an existing file")
	}
}

// TestE2fsck has e2fsprogs check both filesystems Prepare wrote, where it is
// installed (CI): go-diskfs writes ext4 itself, a bug there would only show
// on the camera.
func TestE2fsck(t *testing.T) {
	e2fsck, err := exec.LookPath("e2fsck")
	if err != nil {
		e2fsck = "/opt/homebrew/opt/e2fsprogs/sbin/e2fsck"
		if _, err := os.Stat(e2fsck); err != nil {
			t.Skip("e2fsck not installed")
		}
	}
	path := fakeCard(t, 3)
	if err := Prepare(path, install()); err != nil {
		t.Fatal(err)
	}
	img, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := diskfs.Open(path, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	for _, n := range []int{rootfsPart, dataPart} {
		p, err := d.GetPartition(n)
		if err != nil {
			t.Fatal(err)
		}
		part := filepath.Join(t.TempDir(), "part.img")
		if err := os.WriteFile(part, img[p.GetStart():p.GetStart()+p.GetSize()], 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(e2fsck, "-fn", part).CombinedOutput(); err != nil {
			t.Errorf("partition %d: e2fsck: %v\n%s", n, err, out)
		}
	}
}
