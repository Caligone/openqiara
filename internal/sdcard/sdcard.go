// Package sdcard prepares a Qiara camera's SD card for OpenQiara: what
// scripts/sd_setup*.sh do with debugfs and mke2fs, in Go, so that one
// installer runs on every OS (#95).
//
// The card is any io.ReaderAt and io.WriterAt: an image file, or the card's
// raw device opened by the caller. go-diskfs only ever works on temporary
// files; the card itself is read and written in large aligned blocks, as raw
// devices on macOS and Windows want, and only once everything is built and
// checked.
package sdcard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"

	"github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/ext4"
)

// Card is the SD card, or an image of it.
type Card interface {
	io.ReaderAt
	io.WriterAt
}

// ErrNotQiara: the card does not come from a Qiara camera.
var ErrNotQiara = errors.New("cette carte ne vient pas d'une caméra Qiara")

const (
	sector  = 512
	chunk   = 1 << 20               // card I/O unit: a multiple of any sector size
	rcSPath = "etc/init.d/rcS.real" // go-diskfs paths: no leading /
)

// Install is what goes on the card.
type Install struct {
	Daemon    []byte // openqiarad, built for the camera (32-bit ARM)
	BootSh    []byte // scripts/camera_boot.sh, which becomes /data/boot.sh
	WifiSSID  string
	WifiPass  string
	SSHPubKey []byte // without it, nobody can log into the camera
	// Satellite makes the camera one more camera of a hub camera (#96),
	// paired to it over the radio, instead of the hub.
	Satellite bool
}

func (in Install) validate() error {
	f, err := elf.NewFile(bytes.NewReader(in.Daemon))
	if err != nil || f.Machine != elf.EM_ARM {
		return errors.New("le programme téléchargé n'est pas fait pour la caméra")
	}
	if len(in.BootSh) == 0 {
		return errors.New("script de démarrage manquant")
	}
	if in.WifiSSID == "" || in.WifiPass == "" {
		return errors.New("nom et mot de passe du Wi-Fi requis")
	}
	// The camera reads the Wi-Fi files line by line: a line break would cut
	// them in silence.
	if strings.ContainsAny(in.WifiSSID+in.WifiPass, "\r\n") {
		return errors.New("le nom ou le mot de passe du Wi-Fi contient un retour à la ligne")
	}
	key := string(bytes.TrimSpace(in.SSHPubKey))
	if !strings.HasPrefix(key, "ssh-ed25519 ") && !strings.HasPrefix(key, "ssh-rsa ") && !strings.HasPrefix(key, "ecdsa-sha2-") {
		return errors.New("clé SSH publique invalide : elle commence par ssh-ed25519, ssh-rsa ou ecdsa-sha2-")
	}
	return nil
}

// partition is a span of the card, in bytes.
type partition struct{ start, size int64 }

// partitions reads the card's MBR. A Qiara card holds the rootfs, /data and
// /media, in this order, all Linux partitions.
func partitions(card io.ReaderAt) (rootfs, data partition, err error) {
	// 4 KiB, not just the MBR's 512 bytes: a raw device reads whole sectors.
	mbr := make([]byte, 4096)
	if err := readAt(card, mbr, 0); err != nil {
		return rootfs, data, fmt.Errorf("lecture de la carte : %w", err)
	}
	if mbr[510] != 0x55 || mbr[511] != 0xaa {
		return rootfs, data, ErrNotQiara
	}
	var parts []partition
	for i := range 3 {
		e := mbr[446+16*i:]
		if e[4] != 0x83 { // Linux
			return rootfs, data, ErrNotQiara
		}
		parts = append(parts, partition{
			start: int64(binary.LittleEndian.Uint32(e[8:])) * sector,
			size:  int64(binary.LittleEndian.Uint32(e[12:])) * sector,
		})
	}
	for _, p := range parts[:2] {
		if p.start%chunk != 0 || p.size%chunk != 0 {
			return rootfs, data, fmt.Errorf("%w : partitions pas alignées sur 1 Mio", ErrNotQiara)
		}
	}
	return parts[0], parts[1], nil
}

// Check tells whether the card comes from a Qiara camera, from its
// partitions, without writing anything.
func Check(card io.ReaderAt) error {
	_, _, err := partitions(card)
	return err
}

// Prepare installs OpenQiara on the card: replays the rootfs's journal,
// patches its boot script and recreates /data with the install's files and
// the sensors Qiara paired (keptFiles).
// Both are built in temporary files and checked first; then the card is
// written and read back: /data, then the rootfs, and last the two blocks
// that tell its journal was replayed. An install cut short leaves a card
// whose journal still replays and whose boot script is either the old one
// or the new one; running Prepare again finishes it.
func Prepare(card Card, in Install) error {
	if err := in.validate(); err != nil {
		return err
	}
	rootfsPart, dataPart, err := partitions(card)
	if err != nil {
		return err
	}

	rootfs, err := os.CreateTemp("", "openqiara-rootfs-*.img")
	if err != nil {
		return err
	}
	defer func() { _ = rootfs.Close(); _ = os.Remove(rootfs.Name()) }()
	sums, err := copyOut(rootfs, card, rootfsPart)
	if err != nil {
		return err
	}
	last, err := patchRootfs(rootfs, rootfsPart.size)
	if err != nil {
		return err
	}

	data, err := os.CreateTemp("", "openqiara-data-*.img")
	if err != nil {
		return err
	}
	defer func() { _ = data.Close(); _ = os.Remove(data.Name()) }()
	if err := buildData(data, dataPart.size, append(in.files(), keptFiles(card, dataPart)...)); err != nil {
		return err
	}

	// Nothing has touched the card so far.
	if err := copyIn(card, dataPart, data, nil); err != nil {
		return err
	}
	return copyIn(card, rootfsPart, rootfs, sums, last...)
}

// readAt fills b from r at off. A ReaderAt may report io.EOF along with a
// full read of the last block.
func readAt(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if err == io.EOF && n == len(b) {
		return nil
	}
	return err
}

// syncCard flushes the card's cache when it has one (a Linux /dev/sdX), so
// that reading back reads the card.
func syncCard(card Card) {
	if s, ok := card.(interface{ Sync() error }); ok {
		_ = s.Sync() // raw devices without a cache refuse it: nothing to flush
	}
	dropCache(card)
}

// writeBack writes b to the card at off, then reads it back.
func writeBack(card Card, b []byte, off int64) error {
	if _, err := card.WriteAt(b, off); err != nil {
		return fmt.Errorf("écriture sur la carte : %w", err)
	}
	syncCard(card)
	back := make([]byte, len(b))
	if err := readAt(card, back, off); err != nil || !bytes.Equal(back, b) {
		return errors.New("la carte ne relit pas ce qui vient d'y être écrit : carte ou lecteur défaillant")
	}
	return nil
}

// copyOut copies a partition of the card to f, and returns each chunk's
// hash, to write back only what changes.
func copyOut(f *os.File, card io.ReaderAt, p partition) ([][32]byte, error) {
	buf := make([]byte, chunk)
	var sums [][32]byte
	for off := int64(0); off < p.size; off += chunk {
		if err := readAt(card, buf, p.start+off); err != nil {
			return nil, fmt.Errorf("lecture de la carte : %w", err)
		}
		if _, err := f.WriteAt(buf, off); err != nil {
			return nil, err
		}
		sums = append(sums, sha256.Sum256(buf))
	}
	return sums, nil
}

// holdSize is the span written last around each held-back offset: one
// 4 KiB sector, the largest a raw device asks to align on.
const holdSize = 4096

// copyIn writes f to a partition of the card, the chunks whose hash differs
// from sums (all, when sums is nil), each read back. The spans at the
// offsets last keep the card's bytes meanwhile, and are written at the end,
// in order.
func copyIn(card Card, p partition, f *os.File, sums [][32]byte, last ...int64) error {
	for i := range last {
		last[i] = last[i] / holdSize * holdSize
	}
	buf := make([]byte, chunk)
	for i, off := 0, int64(0); off < p.size; i, off = i+1, off+chunk {
		if _, err := f.ReadAt(buf, off); err != nil {
			return err
		}
		for _, h := range last {
			if h >= off && h < off+chunk {
				if err := readAt(card, buf[h-off:h-off+holdSize], p.start+h); err != nil {
					return fmt.Errorf("lecture de la carte : %w", err)
				}
			}
		}
		if sums != nil && sha256.Sum256(buf) == sums[i] {
			continue
		}
		if err := writeBack(card, buf, p.start+off); err != nil {
			return err
		}
	}
	for _, h := range last {
		b := make([]byte, holdSize)
		if _, err := f.ReadAt(b, h); err != nil {
			return err
		}
		if err := writeBack(card, b, p.start+h); err != nil {
			return err
		}
	}
	return nil
}

// patchRootfs replays the rootfs image f's journal and applies patchRcS to
// it. It returns the offsets to write last (replayJournal).
func patchRootfs(f *os.File, size int64) (last []int64, err error) {
	sb := make([]byte, 128)
	if _, err := f.ReadAt(sb, sbOffset); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint16(sb[sbMagic:]) != 0xef53 {
		return nil, ErrNotQiara
	}
	if last, err = replayJournal(f); err != nil {
		return nil, err
	}
	fs, err := ext4.Read(file.New(f, false), size, 0, sector)
	if err != nil {
		return nil, fmt.Errorf("%w : système illisible (%v)", ErrNotQiara, err)
	}
	rc, err := fs.ReadFile(rcSPath)
	if err != nil {
		return nil, fmt.Errorf("%w : /%s manquant", ErrNotQiara, rcSPath)
	}
	patched, changed := patchRcS(rc)
	if !changed {
		return last, nil
	}
	if err := put(fs, rcSPath, patched, 0o755); err != nil {
		return nil, err
	}
	if got, err := fs.ReadFile(rcSPath); err != nil || !bytes.Equal(got, patched) {
		return nil, errors.New("vérification du script de démarrage : contenu différent")
	}
	return last, nil
}

// autostart starts OpenQiara at boot, as sd_setup.sh adds it.
const autostart = "\n\n# === OpenQiara autostart (added by sd_setup) ===\n" +
	"[ -x /data/boot.sh ] && /data/boot.sh >> /data/boot_debug.log 2>&1 &\n"

// patchRcS patches the camera's boot script, and tells whether it changed:
//   - keep the journal on /data: the stock script strips it at each boot,
//     and a power cut then lets e2fsck -y gut the partition. Also drops
//     e2fsck's -c, a badblocks scan that wears the card at each boot.
//   - start OpenQiara at boot.
func patchRcS(rc []byte) ([]byte, bool) {
	s := string(rc)
	s = strings.ReplaceAll(s, "tune2fs -O ^has_journal", "tune2fs -O has_journal")
	s = strings.ReplaceAll(s, "e2fsck -c -y -f /dev/mmcblk0p2", "e2fsck -y -f /dev/mmcblk0p2")
	if !strings.Contains(s, "OpenQiara autostart") {
		s += autostart
	}
	return []byte(s), s != string(rc)
}

// dataFile is a file of /data.
type dataFile struct {
	name string
	data []byte
	mode os.FileMode
}

func (in Install) files() []dataFile {
	files := []dataFile{
		{"openqiarad", in.Daemon, 0o755},
		{"boot.sh", in.BootSh, 0o755},
		{"wifi_ssid", []byte(in.WifiSSID), 0o644},
		{"wifi_pass", []byte(in.WifiPass), 0o644},
		// Without it, the radio chip starts as a router and the radio is
		// dead.
		{"bridge", nil, 0o644},
		{"ssh_authorized_keys", in.SSHPubKey, 0o644},
	}
	if in.Satellite {
		// It keeps the bridge: it starts once as a hub, to wipe the
		// network the vendor's software made up, then turns itself into a
		// satellite (cmd/openqiarad/satellite.go).
		files = append(files, dataFile{"satellite", nil, 0o644})
	}
	return files
}

// buildData builds /data in f, as sd_setup.sh does with mke2fs: 4 KiB
// blocks for the daemon binary, few inodes, and a journal so that a power
// cut does not wipe the partition. Then reads the files back.
func buildData(f *os.File, size int64, files []dataFile) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	fs, err := ext4.Create(file.New(f, false), size, 0, sector,
		&ext4.Params{SectorsPerBlock: 4096 / sector, InodeCount: 128,
			// Room to grow the fs needs backup groups, which 20 MB in 4 KiB
			// blocks does not have; /data never grows.
			Features: []ext4.FeatureOpt{ext4.WithFeatureReservedGDTBlocksForExpansion(false)}})
	if err != nil {
		return fmt.Errorf("création de /data : %w", err)
	}
	for _, df := range files {
		if dir := pathpkg.Dir(df.name); dir != "." {
			if _, err := fs.ReadDir(dir); err != nil {
				if err := fs.Mkdir(dir); err != nil {
					return fmt.Errorf("création de /data/%s : %w", dir, err)
				}
			}
		}
		if err := put(fs, df.name, df.data, df.mode); err != nil {
			if strings.Contains(err.Error(), "allocate") {
				return errors.New("le programme ne tient pas dans la partition /data de la carte")
			}
			return err
		}
	}
	for _, df := range files {
		got, err := fs.ReadFile(df.name)
		if err != nil || !bytes.Equal(got, df.data) {
			return fmt.Errorf("vérification de /data/%s : contenu différent", df.name)
		}
		if st, err := fs.Stat(df.name); err != nil || st.Mode().Perm() != df.mode {
			return fmt.Errorf("vérification de /data/%s : droits différents", df.name)
		}
	}
	return nil
}

// What /data keeps across an install, so that installing again only
// changes the Wi-Fi and the program:
//   - fbxhome's state, which openqiarad imports at its first start to serve
//     the sensors Qiara paired without pairing them again
//     (camera.ImportFbxhomeRadio); their keys are in the camera's radio
//     chip, not on the card
//   - openqiarad's config (sensors, settings), alarm state and HomeKit
//     pairings
var (
	keptName = regexp.MustCompile(`^(fbxhome\.xml\.[0-9]|openqiara\.json|openqiara_alarm\.json)$`)
	keptDirs = []string{"homekit"}
)

// keptFiles reads the files /data keeps from the card's /data. A /data it
// cannot read, a new card's say, keeps nothing: the sensors are then paired
// again from the camera's page.
func keptFiles(card io.ReaderAt, p partition) []dataFile {
	f, err := os.CreateTemp("", "openqiara-olddata-*.img")
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	if _, err := copyOut(f, card, p); err != nil {
		return nil
	}
	// Its journal too: the camera was unplugged while writing its state.
	if _, err := replayJournal(f); err != nil {
		return nil
	}
	fs, err := ext4.Read(file.New(f, true), p.size, 0, sector)
	if err != nil {
		return nil
	}
	var kept []dataFile
	var walk func(dir string, keep func(name string) bool)
	walk = func(dir string, keep func(string) bool) {
		entries, _ := fs.ReadDir(dir)
		for _, e := range entries {
			name := pathpkg.Join(dir, e.Name())
			switch {
			case e.IsDir() && slices.Contains(keptDirs, name):
				walk(name, func(string) bool { return true })
			case !e.Type().IsRegular() || !keep(e.Name()):
			default:
				info, err := fs.Stat(name) // its DirEntry.Info has no mode
				if err != nil {
					continue
				}
				if b, err := fs.ReadFile(name); err == nil {
					kept = append(kept, dataFile{name, b, info.Mode().Perm()})
				}
			}
		}
	}
	walk(".", keptName.MatchString)
	return kept
}

// put writes the file name (no leading /). go-diskfs fails to rewrite an
// existing file in place, so it is removed first; its OpenFile wants a
// leading /, its other methods none.
func put(fs filesystem.FileSystem, name string, data []byte, mode os.FileMode) error {
	path := "/" + name
	// Its Stat error for a missing file is not fs.ErrNotExist: the parent
	// directory tells instead.
	entries, err := fs.ReadDir(pathpkg.Dir(name))
	if err != nil {
		return fmt.Errorf("read %s: %w", pathpkg.Dir(name), err)
	}
	for _, e := range entries {
		if e.Name() != pathpkg.Base(name) {
			continue
		}
		if err := fs.Remove(path); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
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

// Backup copies the size bytes of the card to the image dst, reporting the
// bytes done. The card holds the only copy of the camera's keys: it is saved
// before anything is written. The image only takes its name once complete.
func Backup(ctx context.Context, dst string, card io.ReaderAt, size int64, progress func(done, total int64)) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("copie de la carte : %s existe déjà", dst)
	}
	part := dst + ".part"
	out, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("création de la copie : %w", err)
	}
	err = backup(ctx, out, card, size, progress)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(part, dst)
	}
	if err != nil {
		_ = os.Remove(part)
		return fmt.Errorf("copie de la carte : %w", err)
	}
	return nil
}

func backup(ctx context.Context, out *os.File, card io.ReaderAt, size int64, progress func(done, total int64)) error {
	buf := make([]byte, chunk)
	for done := int64(0); done < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(chunk), size-done)
		if err := readAt(card, buf[:n], done); err != nil {
			return err
		}
		if _, err := out.Write(buf[:n]); err != nil {
			return err
		}
		done += n
		if progress != nil {
			progress(done, size)
		}
	}
	return out.Sync()
}
