package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The installer runs as administrator (its manifest asks for it): Windows
// gives a disk's raw device to administrators only, and has no authopen.

var driveID = regexp.MustCompile(`^PhysicalDrive(\d+)$`)

// systemCards lists the removable disks on an SD or USB bus, the card
// readers among them. virtual has no meaning on Windows.
func systemCards(bool) ([]card, error) {
	// Get-Disk ships with Windows 8 and later.
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		`Get-Disk | Where-Object { $_.BusType -in 'SD','USB','MMC' -and -not $_.IsBoot -and -not $_.IsSystem } | `+
			`Select-Object Number,FriendlyName,Size | ConvertTo-Json -Compress`)
	// No console window flashing over the installer's.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("liste des disques : %w", err)
	}
	var disks []struct {
		Number       int
		FriendlyName string
		Size         int64
	}
	text := strings.TrimSpace(string(out))
	if strings.HasPrefix(text, "{") { // a single disk is not a list
		text = "[" + text + "]"
	}
	if text != "" {
		if err := json.Unmarshal([]byte(text), &disks); err != nil {
			return nil, fmt.Errorf("liste des disques : %w", err)
		}
	}
	var cards []card
	for _, d := range disks {
		if d.Size <= 0 {
			continue // a reader without a card
		}
		id := "PhysicalDrive" + strconv.Itoa(d.Number)
		cards = append(cards, card{ID: id, Name: d.FriendlyName, Size: d.Size, path: `\\.\` + id})
	}
	return cards, nil
}

// Windows refuses writes to the sectors of a mounted volume, a card's ext4
// partitions included (it mounts them as RAW). Each volume of the card is
// locked and dismounted, and stays so while the installer holds its handle.
const (
	fsctlLockVolume                 = 0x00090018
	fsctlDismountVolume             = 0x00090020
	ioctlVolumeGetVolumeDiskExtents = 0x00560000
	ioctlStorageEjectMedia          = 0x002D4808
	maxExtents                      = 8
)

var (
	locksMu sync.Mutex
	locks   = map[string][]windows.Handle{} // card id → its volumes, locked
)

// lockVolumes locks and dismounts the volumes on disk n. Every volume of the
// card must lock: one left mounted makes Windows refuse the writes to its
// sectors ("Access is denied").
func lockVolumes(n uint32) ([]windows.Handle, error) {
	name := make([]uint16, windows.MAX_PATH)
	find, err := windows.FindFirstVolume(&name[0], uint32(len(name)))
	if err != nil {
		return nil, fmt.Errorf("liste des volumes : %w", err)
	}
	defer func() { _ = windows.FindVolumeClose(find) }()
	var held []windows.Handle
	for {
		// \\?\Volume{…}\ opens the volume once its trailing \ is dropped.
		path := strings.TrimSuffix(windows.UTF16ToString(name), `\`)
		on, err := volumeOnDisk(path, n)
		if err != nil {
			log.Printf("volume %s: %v", path, err)
		}
		if on {
			h, err := lockVolume(path)
			if err != nil {
				log.Printf("volume %s on disk %d: %v", path, n, err)
				unlock(held)
				return nil, errors.New("la carte est utilisée par une autre application : fermez les fenêtres qui l'affichent, puis réessayez")
			}
			log.Printf("volume %s on disk %d: locked, dismounted", path, n)
			held = append(held, h)
		}
		if err := windows.FindNextVolume(find, &name[0], uint32(len(name))); err != nil {
			break // ERROR_NO_MORE_FILES
		}
	}
	log.Printf("disk %d: %d volumes locked", n, len(held))
	return held, nil
}

// volumeOnDisk tells whether the volume at path lies on disk n. It opens the
// volume without access rights: enough to ask, and never refused.
func volumeOnDisk(path string, n uint32) (bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	// VOLUME_DISK_EXTENTS: a count, then {disk number, offset, length}s.
	type extent struct {
		Disk          uint32
		_             uint32
		Start, Length int64
	}
	var buf struct {
		Count   uint32
		_       uint32
		Extents [maxExtents]extent
	}
	var ret uint32
	if err := windows.DeviceIoControl(h, ioctlVolumeGetVolumeDiskExtents, nil, 0,
		(*byte)(unsafe.Pointer(&buf)), uint32(unsafe.Sizeof(buf)), &ret, nil); err != nil {
		return false, nil // a CD drive, a volume without extents: not the card's
	}
	for i := range min(buf.Count, maxExtents) {
		if buf.Extents[i].Disk == n {
			return true, nil
		}
	}
	return false, nil
}

// lockVolume opens the volume at path, locks and dismounts it. The lock
// lasts as long as the handle.
func lockVolume(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, fmt.Errorf("open: %w", err)
	}
	var ret uint32
	if err := windows.DeviceIoControl(h, fsctlLockVolume, nil, 0, nil, 0, &ret, nil); err != nil {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("lock: %w", err)
	}
	if err := windows.DeviceIoControl(h, fsctlDismountVolume, nil, 0, nil, 0, &ret, nil); err != nil {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("dismount: %w", err)
	}
	return h, nil
}

func unlock(held []windows.Handle) {
	for _, h := range held {
		_ = windows.CloseHandle(h) // closing unlocks
	}
}

// openCard locks the card's volumes, then opens its raw device for reading
// and writing.
func openCard(c card) (*os.File, error) {
	m := driveID.FindStringSubmatch(c.ID)
	if m == nil {
		return nil, errors.New("carte inconnue")
	}
	n, _ := strconv.ParseUint(m[1], 10, 32)
	held, err := lockVolumes(uint32(n))
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(c.path, os.O_RDWR, 0)
	if err != nil {
		unlock(held)
		return nil, fmt.Errorf("accès à la carte : %w", err)
	}
	// The disk itself locks too on some Windows versions (Rufus does it);
	// a refusal is not fatal, the volumes are what matters.
	var ret uint32
	if err := windows.DeviceIoControl(windows.Handle(f.Fd()), fsctlLockVolume, nil, 0, nil, 0, &ret, nil); err != nil {
		log.Printf("%s: lock: %v", c.ID, err)
	}
	locksMu.Lock()
	locks[c.ID] = held
	locksMu.Unlock()
	return f, nil
}

// ejectCard gives the volumes back and ejects the card.
func ejectCard(c card) error {
	locksMu.Lock()
	held := locks[c.ID]
	delete(locks, c.ID)
	locksMu.Unlock()
	unlock(held)
	p, err := windows.UTF16PtrFromString(c.path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var ret uint32
	return windows.DeviceIoControl(h, ioctlStorageEjectMedia, nil, 0, nil, 0, &ret, nil)
}
