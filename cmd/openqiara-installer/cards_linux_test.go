package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Only removable USB disks and SD cards holding a card are offered, never
// the computer's own disks.
func TestListCards(t *testing.T) {
	root := t.TempDir()
	block := filepath.Join(root, "block")
	if err := os.Mkdir(block, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := func(id, bus string, attrs map[string]string) {
		dir := filepath.Join(root, "devices", bus, id)
		if err := os.MkdirAll(filepath.Join(dir, "device"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, v := range attrs {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(v+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(dir, filepath.Join(block, id)); err != nil {
			t.Fatal(err)
		}
	}
	disk("sda", "usb2", map[string]string{"removable": "1", "size": "7744512", "device/vendor": "NORELSYS", "device/model": "1081CS0  "})
	disk("sdb", "usb2", map[string]string{"removable": "1", "size": "0"})            // empty reader
	disk("sdc", "ata1", map[string]string{"removable": "0", "size": "500000"})       // internal disk
	disk("sdd", "usb3", map[string]string{"removable": "0", "size": "900000"})       // USB hard disk
	disk("mmcblk0", "mmc0", map[string]string{"size": "9000", "device/type": "MMC"}) // eMMC
	disk("mmcblk1", "mmc1", map[string]string{"size": "8000", "device/type": "SD"})
	disk("nvme0n1", "pci0", map[string]string{"removable": "0", "size": "500118192"})

	got, err := listCards(block)
	if err != nil {
		t.Fatal(err)
	}
	want := []card{
		{ID: "mmcblk1", Name: "Lecteur de carte intégré", Size: 8000 * 512, path: "/dev/mmcblk1"},
		{ID: "sda", Name: "NORELSYS 1081CS0", Size: 7744512 * 512, path: "/dev/sda"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestMountedParts(t *testing.T) {
	mounts := "/dev/nvme0n1p2 / ext4 rw 0 0\n" +
		"/dev/sda1 /run/media/a/x ext4 ro 0 0\n" +
		"/dev/sda1 /mnt ext4 ro 0 0\n" +
		"/dev/sdaa1 /run/media/a/y ext4 rw 0 0\n" +
		"/dev/mmcblk1p2 /run/media/a/z ext4 rw 0 0\n"
	if got := mountedParts(mounts, "sda"); !slices.Equal(got, []string{"/dev/sda1"}) {
		t.Errorf("sda: %v", got)
	}
	if got := mountedParts(mounts, "mmcblk1"); !slices.Equal(got, []string{"/dev/mmcblk1p2"}) {
		t.Errorf("mmcblk1: %v", got)
	}
}
