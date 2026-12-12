package sdcard

import (
	"bytes"
	"encoding/binary"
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
	be.PutUint32(jsb[0x28:], jIncompat64Bit|jIncompatCsum3)
	write(0, jsb)

	d := block(jDescriptor, 5) // csum v3 tags: 16 bytes, same UUID
	be.PutUint32(d[12:], uint32(x))
	be.PutUint32(d[16:], jFlagSameUUID|jFlagEscape)
	be.PutUint32(d[28:], uint32(y))
	be.PutUint32(d[32:], jFlagSameUUID|jFlagLastTag)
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
	be.PutUint32(d[16:], jFlagSameUUID|jFlagLastTag)
	write(7, d)
	write(8, fill('C'))

	le.PutUint32(sb[sbIncompat:], le.Uint32(sb[sbIncompat:])|incompatRecover)
	if le.Uint32(sb[sbRoCompat:])&roCompatCsum != 0 {
		le.PutUint32(sb[sbChecksum:], crc32c(sb[:sbChecksum]))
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

	if err := replayJournal(f); err != nil {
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
	// Replaying a clean fs changes nothing.
	if err := replayJournal(f); err != nil {
		t.Fatal(err)
	}
	if e2fsck := e2fsckPath(t); e2fsck != "" {
		if out, err := exec.Command(e2fsck, "-fn", f.Name()).CombinedOutput(); err != nil {
			t.Errorf("e2fsck after replay: %v\n%s", err, out)
		}
	}
}
