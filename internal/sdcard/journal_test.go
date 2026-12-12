package sdcard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// dirtyRootfs extracts the fake card's rootfs and writes a journal to
// replay in it, as a camera unplugged leaves: transaction 5 logs blocks X
// (stored escaped) and Y, transaction 6 revokes Y, transaction 7 logs Z but never commits.
func dirtyRootfs(t *testing.T) (f *os.File, bs, x, y, z int64) {
	t.Helper()
	img, err := os.ReadFile(fakeCard(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rootfs.img")
	if err := os.WriteFile(path, img[mib:25*mib], 0o600); err != nil {
		t.Fatal(err)
	}
	f, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	sb := make([]byte, 1024)
	_, _ = f.ReadAt(sb, sbOffset)
	le, be := binary.LittleEndian, binary.BigEndian
	bs = int64(1024) << le.Uint32(sb[sbLogBlockSize:])
	jb, err := journalExtents(f, sb, bs)
	if err != nil {
		t.Fatal(err)
	}
	// Free blocks near the end of the fs stand for the logged ones.
	blocks := int64(le.Uint32(sb[4:]))
	x, y, z = blocks-3, blocks-2, blocks-1

	write := func(n int64, b []byte) {
		t.Helper()
		if _, err := f.WriteAt(b, jb[n]*bs); err != nil {
			t.Fatal(err)
		}
	}
	block := func(kind, seq uint32) []byte {
		b := make([]byte, bs)
		be.PutUint32(b, jMagic)
		be.PutUint32(b[4:], kind)
		be.PutUint32(b[8:], seq)
		return b
	}
	fill := func(c byte) []byte { return bytes.Repeat([]byte{c}, int(bs)) }

	jsb := make([]byte, bs)
	_, _ = f.ReadAt(jsb, jb[0]*bs)
	be.PutUint32(jsb, jMagic)
	be.PutUint32(jsb[4:], jSuperblockV2)
	be.PutUint32(jsb[0x10:], uint32(len(jb)))
	be.PutUint32(jsb[0x14:], 1)
	be.PutUint32(jsb[0x18:], 5)
	be.PutUint32(jsb[0x1c:], 1)
	be.PutUint32(jsb[0xc:], uint32(bs))
	be.PutUint32(jsb[0x28:], jIncompatRev|jIncompat64Bit) // no checksums: TestReplayJournalOracle covers them
	write(0, jsb)

	d := block(jDescriptor, 5) // 64-bit tags: 12 bytes, flags at 6, same UUID
	be.PutUint32(d[12:], uint32(x))
	be.PutUint16(d[18:], jFlagSameUUID|jFlagEscape)
	be.PutUint32(d[24:], uint32(y))
	be.PutUint16(d[30:], jFlagSameUUID|jFlagLastTag)
	write(1, d)
	write(2, fill('A'))
	write(3, fill('B'))
	write(4, block(jCommit, 5))
	r := block(jRevoke, 6)
	be.PutUint32(r[12:], 16+8)
	be.PutUint64(r[16:], uint64(y))
	write(5, r)
	write(6, block(jCommit, 6))
	d = block(jDescriptor, 7)
	be.PutUint32(d[12:], uint32(z))
	be.PutUint16(d[18:], jFlagSameUUID|jFlagLastTag)
	write(7, d)
	write(8, fill('C'))

	le.PutUint32(sb[sbIncompat:], le.Uint32(sb[sbIncompat:])|incompatRecover)
	if le.Uint32(sb[sbRoCompat:])&roCompatCsum != 0 {
		le.PutUint32(sb[sbChecksum:], crc32c(^uint32(0), sb[:sbChecksum]))
	}
	if _, err := f.WriteAt(sb, sbOffset); err != nil {
		t.Fatal(err)
	}
	return f, bs, x, y, z
}

func TestReplayJournal(t *testing.T) {
	f, bs, x, y, z := dirtyRootfs(t)
	before := func(n int64) []byte {
		b := make([]byte, bs)
		_, _ = f.ReadAt(b, n*bs)
		return b
	}
	oldY, oldZ := before(y), before(z)

	if _, err := replayJournal(f); err != nil {
		t.Fatal(err)
	}
	wantX := bytes.Repeat([]byte{'A'}, int(bs))
	binary.BigEndian.PutUint32(wantX, jMagic) // unescaped
	if got := before(x); !bytes.Equal(got, wantX) {
		t.Errorf("committed block not replayed: %q…", got[:8])
	}
	if !bytes.Equal(before(y), oldY) {
		t.Error("revoked block replayed")
	}
	if !bytes.Equal(before(z), oldZ) {
		t.Error("uncommitted block replayed")
	}
	sb := make([]byte, 1024)
	_, _ = f.ReadAt(sb, sbOffset)
	if binary.LittleEndian.Uint32(sb[sbIncompat:])&incompatRecover != 0 {
		t.Error("fs still needs recovery")
	}
	// A clean fs has nothing to replay.
	if last, err := replayJournal(f); err != nil || last != nil {
		t.Fatal(last, err)
	}
	if e2fsck := e2fsckPath(t); e2fsck != "" {
		if out, err := exec.Command(e2fsck, "-fn", f.Name()).CombinedOutput(); err != nil {
			t.Errorf("e2fsck after replay: %v\n%s", err, out)
		}
	}
}

// TestReplayJournalOracle has e2fsprogs write a journal (debugfs) with what
// a camera's has: checksums v3, 64 bits, revokes, an escaped block, then
// checks the replay against e2fsck's, block by block. A torn commit and a
// corrupt logged block, as an unplugged card may hold, too.
func TestReplayJournalOracle(t *testing.T) {
	e2fsck := e2fsckPath(t)
	if e2fsck == "" {
		t.Skip("e2fsprogs not installed")
	}
	bin := filepath.Dir(e2fsck)
	dir := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	data := bytes.Repeat([]byte("openqiara"), 1000)[:8192]
	escaped := append(binary.BigEndian.AppendUint32(nil, jMagic), data[4:4096]...)
	_ = os.WriteFile(filepath.Join(dir, "data"), data, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "esc"), escaped, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "cmds"), []byte("jo -c\njw -b 300,301 data\njw -r 302\njc\njo\njw -b 303 esc\njw -r 300\njc\njo\njw -b 304 data\njc\n"), 0o600)
	run("mke2fs", "-q", "-F", "-t", "ext4", "-O", "metadata_csum,64bit", "-b", "4096", "fs.img", "32M")
	run("debugfs", "-w", "-f", "cmds", "fs.img")
	clean, err := os.ReadFile(filepath.Join(dir, "fs.img"))
	if err != nil {
		t.Fatal(err)
	}

	// journalBlock finds the offset of the n-th journal block of a kind;
	// kind 0 is the journal superblock.
	journalBlock := func(img []byte, kind uint32, n int) int64 {
		t.Helper()
		jb, err := journalExtents(bytes.NewReader(img), img[sbOffset:sbOffset+1024], 4096)
		if err != nil {
			t.Fatal(err)
		}
		if kind == 0 {
			return jb[0] * 4096
		}
		for _, b := range jb[1:64] {
			blk := img[b*4096:]
			if binary.BigEndian.Uint32(blk) == jMagic && binary.BigEndian.Uint32(blk[4:]) == kind {
				if n == 0 {
					return b * 4096
				}
				n--
			}
		}
		t.Fatalf("journal block of kind %d not found", kind)
		return 0
	}

	for name, corrupt := range map[string]func([]byte){
		"clean":       func([]byte) {},
		"torn commit": func(img []byte) { img[journalBlock(img, jCommit, 2)+100]++ },
		// The escaped block, right after the second descriptor.
		"bad block": func(img []byte) { img[journalBlock(img, jDescriptor, 1)+4096+50]++ },
	} {
		img := bytes.Clone(clean)
		corrupt(img)
		mine := filepath.Join(dir, "go.img")
		theirs := filepath.Join(dir, "e2fsck.img")
		_ = os.WriteFile(mine, img, 0o600)
		_ = os.WriteFile(theirs, img, 0o600)
		f, err := os.OpenFile(mine, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = replayJournal(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = exec.Command(e2fsck, "-E", "journal_only", "-y", theirs).Run()
		a, _ := os.ReadFile(mine)
		b, _ := os.ReadFile(theirs)
		// The emptied journal's sequence: after a checksum error, e2fsck
		// keeps the old one, the replay moves past; both are valid.
		jsb := journalBlock(a, 0, 0) // kind 0: the superblock, first block
		if binary.BigEndian.Uint32(a[jsb+0x1c:]) != 0 {
			t.Errorf("%s: journal not emptied", name)
		}
		for _, img := range [][]byte{a, b} {
			clear(img[jsb+0x18 : jsb+0x1c])
			clear(img[jsb+0xfc : jsb+0x100])
		}
		for blk := int64(1); blk < int64(len(a))/4096; blk++ { // block 0: times and stats differ
			if !bytes.Equal(a[blk*4096:(blk+1)*4096], b[blk*4096:(blk+1)*4096]) {
				t.Errorf("%s: block %d differs from e2fsck's", name, blk)
			}
		}
		if out, err := exec.Command(e2fsck, "-fn", mine).CombinedOutput(); err != nil {
			t.Errorf("%s: e2fsck after replay: %v\n%s", name, err, out)
		}
	}
}

// cutCard stands for a card pulled out after a number of writes.
type cutCard struct {
	rawDevice
	writes int
}

func (c *cutCard) WriteAt(b []byte, off int64) (int, error) {
	if c.writes == 0 {
		return 0, errors.New("card pulled out")
	}
	c.writes--
	return c.rawDevice.WriteAt(b, off)
}

// An install cut short at any write leaves a card whose journal still
// replays until the very last write, and that a second install finishes.
func TestPrepareCutShort(t *testing.T) {
	rootfs, _, _, _, _ := dirtyRootfs(t)
	dirty, err := os.ReadFile(rootfs.Name())
	if err != nil {
		t.Fatal(err)
	}
	for cut := 0; ; cut++ {
		path := fakeCard(t, 3)
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(dirty, mib); err != nil {
			t.Fatal(err)
		}
		err = Prepare(&cutCard{rawDevice{f}, cut}, install())
		sb := make([]byte, 1024)
		_, _ = f.ReadAt(sb, mib+sbOffset)
		recovering := binary.LittleEndian.Uint32(sb[sbIncompat:])&incompatRecover != 0
		_ = f.Close()
		if err == nil {
			if recovering {
				t.Error("complete install: journal still to replay")
			}
			if cut < 3 {
				t.Errorf("complete after %d writes only", cut)
			}
			return
		}
		if !recovering {
			t.Errorf("cut after %d writes: journal no longer replays", cut)
		}
		if err := prepare(t, path, install()); err != nil {
			t.Fatalf("cut after %d writes: second install: %v", cut, err)
		}
		if e2fsck := e2fsckPath(t); e2fsck != "" {
			img, _ := os.ReadFile(path)
			part := filepath.Join(t.TempDir(), "rootfs.img")
			_ = os.WriteFile(part, img[mib:25*mib], 0o600)
			if out, err := exec.Command(e2fsck, "-fn", part).CombinedOutput(); err != nil {
				t.Errorf("cut after %d writes, installed again: e2fsck: %v\n%s", cut, err, out)
			}
		}
	}
}
