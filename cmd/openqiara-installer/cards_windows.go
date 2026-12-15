package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// The installer runs as administrator (its manifest asks for it): Windows
// gives a disk's raw device to administrators only, and has no authopen.
// Everything goes through the Windows API: an exe that runs PowerShell in a
// hidden window looks like malware to Defender, which then blocks its writes
// to the card.

var driveID = regexp.MustCompile(`^PhysicalDrive(\d+)$`)

const (
	ioctlStorageQueryProperty   = 0x002D1400
	ioctlStorageGetDeviceNumber = 0x002D1080
	ioctlDiskGetLengthInfo      = 0x0007405C
	fsctlLockVolume             = 0x00090018
	fsctlDismountVolume         = 0x00090020
	ioctlStorageEjectMedia      = 0x002D4808

	busUSB = 0x07
	busSD  = 0x0C
	busMMC = 0x0D

	maxDisks = 32
)

// openDevice opens a disk or a volume. access 0 is enough to ask its
// properties, and never refused.
func openDevice(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

func ioctl(h windows.Handle, code uint32, in []byte, out []byte) error {
	var inP, outP *byte
	if len(in) > 0 {
		inP = &in[0]
	}
	if len(out) > 0 {
		outP = &out[0]
	}
	var ret uint32
	return windows.DeviceIoControl(h, code, inP, uint32(len(in)), outP, uint32(len(out)), &ret, nil)
}

// deviceNumber is the disk a disk or volume handle lies on
// (STORAGE_DEVICE_NUMBER: type, number, partition).
func deviceNumber(h windows.Handle) (uint32, error) {
	out := make([]byte, 12)
	if err := ioctl(h, ioctlStorageGetDeviceNumber, nil, out); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(out[4:]), nil
}

// descriptor is what a disk says of itself.
type descriptor struct {
	bus  uint32
	name string
}

// parseDescriptor reads a STORAGE_DEVICE_DESCRIPTOR: vendor and product
// offsets at 12 and 16, bus type at 28; offset 0 means absent.
func parseDescriptor(b []byte) (descriptor, error) {
	if len(b) < 32 {
		return descriptor{}, errors.New("descripteur trop court")
	}
	str := func(at int) string {
		off := int(binary.LittleEndian.Uint32(b[at:]))
		if off == 0 || off >= len(b) {
			return ""
		}
		end := off
		for end < len(b) && b[end] != 0 {
			end++
		}
		return strings.TrimSpace(string(b[off:end]))
	}
	name := strings.TrimSpace(str(12) + " " + str(16))
	if name == "" {
		name = "Carte SD"
	}
	return descriptor{bus: binary.LittleEndian.Uint32(b[28:]), name: name}, nil
}

// systemDisk is the disk Windows runs from, never offered.
func systemDisk() (uint32, bool) {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	h, err := openDevice(`\\.\`+drive, 0)
	if err != nil {
		return 0, false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	n, err := deviceNumber(h)
	return n, err == nil
}

// systemCards lists the disks on an SD, MMC or USB bus with a card in, the
// card readers among them. virtual has no meaning on Windows.
func systemCards(bool) ([]card, error) {
	sys, sysOK := systemDisk()
	log.Printf("cards: system disk %d (%v)", sys, sysOK)
	var cards []card
	for n := range uint32(maxDisks) {
		if sysOK && n == sys {
			continue
		}
		id := "PhysicalDrive" + strconv.Itoa(int(n))
		h, err := openDevice(`\\.\`+id, windows.GENERIC_READ)
		if err != nil {
			if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
				log.Printf("%s: %v", id, err)
			}
			continue // no such disk
		}
		c, ok := cardOf(h, id)
		_ = windows.CloseHandle(h)
		if ok {
			cards = append(cards, c)
		}
	}
	return cards, nil
}

func cardOf(h windows.Handle, id string) (card, bool) {
	// STORAGE_PROPERTY_QUERY: StorageDeviceProperty, PropertyStandardQuery.
	desc := make([]byte, 1024)
	if err := ioctl(h, ioctlStorageQueryProperty, make([]byte, 12), desc); err != nil {
		log.Printf("%s: descriptor: %v", id, err)
		return card{}, false
	}
	d, err := parseDescriptor(desc)
	if err != nil {
		log.Printf("%s: descriptor: %v", id, err)
		return card{}, false
	}
	size := make([]byte, 8)
	lerr := ioctl(h, ioctlDiskGetLengthInfo, nil, size)
	n := int64(binary.LittleEndian.Uint64(size))
	log.Printf("%s: %q, bus %#x, size %d, %v", id, d.name, d.bus, n, lerr)
	if d.bus != busSD && d.bus != busMMC && d.bus != busUSB {
		return card{}, false
	}
	if lerr != nil {
		return card{}, false // a reader without a card
	}
	if n <= 0 {
		return card{}, false
	}
	return card{ID: id, Name: d.name, Size: n, path: `\\.\` + id}, true
}

// Windows refuses writes to the sectors of a mounted volume, a card's ext4
// partitions included (it mounts them as RAW). Each volume of the card is
// locked and dismounted, and stays so while the installer holds its handle.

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
		path := strings.TrimSuffix(windows.UTF16ToString(name[:]), `\`)
		if onDisk(path, n) {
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

// onDisk tells whether the volume at path lies on disk n: its device
// number, which a volume of a removable disk answers (unlike the disk
// extents, which missed a card's rootfs shown as a volume of size 0).
func onDisk(path string, n uint32) bool {
	h, err := openDevice(path, 0)
	if err != nil {
		log.Printf("volume %s: %v", path, err)
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	got, err := deviceNumber(h)
	if err != nil {
		return false // a CD drive, a volume over several disks: not a card's
	}
	return got == n
}

// singleInstance keeps one installer at a time: a second one could not
// lock the card the first holds. The mutex lives as long as the process.
func singleInstance() bool {
	name, _ := windows.UTF16PtrFromString(`Local\OpenQiaraInstaller`)
	_, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		text, _ := windows.UTF16PtrFromString("L'installateur est déjà ouvert.")
		title, _ := windows.UTF16PtrFromString("Installer OpenQiara")
		_, _ = windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONINFORMATION)
		return false
	}
	return true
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
