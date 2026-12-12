package sdcard

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
)

// The camera is never shut down, only unplugged: its rootfs, mounted
// read-write, always comes with a journal holding writes not yet in the fs.
// Linux replays it at the next mount, over what the installer wrote. So the
// installer replays it first, as e2fsck and the kernel do (jbd2), in the
// temporary copy of the rootfs.

// ext4 superblock fields, at 1024 in the fs.
const (
	sbOffset        = 1024
	sbLogBlockSize  = 0x18
	sbInodesPerGrp  = 0x28
	sbMagic         = 0x38
	sbInodeSize     = 0x58
	sbIncompat      = 0x60
	sbRoCompat      = 0x64
	sbJournalInum   = 0xe0
	sbDescSize      = 0xfe
	sbChecksum      = 0x3fc
	incompatRecover = 0x4
	incompat64Bit   = 0x80
	roCompatCsum    = 0x400 // metadata_csum
)

// jbd2, big endian.
const (
	jMagic         = 0xc03b3998
	jDescriptor    = 1
	jCommit        = 2
	jSuperblockV1  = 3
	jSuperblockV2  = 4
	jRevoke        = 5
	jIncompatRev   = 0x1
	jIncompat64Bit = 0x2
	jIncompatCsum3 = 0x10
	jCsumCrc32c    = 4
	jFlagEscape    = 0x1
	jFlagSameUUID  = 0x2
	jFlagLastTag   = 0x8
	jSuperblockLen = 1024
)

// errJournal: a journal the installer does not replay, rather than guess.
var errJournal = errors.New("journal de la carte illisible : ne pas remettre la carte dans la caméra, restaurer la copie de la carte puis recommencer")

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// crc32c as ext4 and jbd2 compute it: raw, from seed, no final inversion.
func crc32c(seed uint32, b []byte) uint32 { return ^crc32.Update(^seed, castagnoli, b) }

// fsImage is an ext4 filesystem in a file.
type fsImage interface {
	io.ReaderAt
	io.WriterAt
}

// replayJournal replays the ext4 journal of fs, if it needs it, then marks
// the fs clean. It returns the offsets of the two blocks that tell the
// replay is done, the journal superblock's then the fs superblock's: the
// card must get them last, in this order, so that an install cut short
// leaves a card whose journal is still whole and replays.
func replayJournal(fs fsImage) (last []int64, err error) {
	sb := make([]byte, 1024)
	if _, err := fs.ReadAt(sb, sbOffset); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if le.Uint32(sb[sbIncompat:])&incompatRecover == 0 {
		return nil, nil
	}
	csum := le.Uint32(sb[sbRoCompat:])&roCompatCsum != 0
	if csum && le.Uint32(sb[sbChecksum:]) != crc32c(^uint32(0), sb[:sbChecksum]) {
		return nil, errors.New("superbloc du système corrompu")
	}
	bs := int64(1024) << le.Uint32(sb[sbLogBlockSize:])

	jblocks, err := journalExtents(fs, sb, bs)
	if err != nil {
		return nil, err
	}
	j := &journal{fs: fs, bs: bs, blocks: jblocks}
	if err := j.replay(); err != nil {
		return nil, err
	}

	// Re-read: the replay may have rewritten the superblock itself.
	if _, err := fs.ReadAt(sb, sbOffset); err != nil {
		return nil, err
	}
	le.PutUint32(sb[sbIncompat:], le.Uint32(sb[sbIncompat:])&^incompatRecover)
	if csum {
		le.PutUint32(sb[sbChecksum:], crc32c(^uint32(0), sb[:sbChecksum]))
	}
	if _, err := fs.WriteAt(sb, sbOffset); err != nil {
		return nil, err
	}
	return []int64{jblocks[0] * bs, sbOffset / bs * bs}, nil
}

// journalExtents maps the journal inode's blocks: journal block i is at fs
// block result[i].
func journalExtents(fs io.ReaderAt, sb []byte, bs int64) ([]int64, error) {
	le := binary.LittleEndian
	inum := int64(le.Uint32(sb[sbJournalInum:]))
	if inum == 0 {
		return nil, errJournal // external journal
	}
	ipg := int64(le.Uint32(sb[sbInodesPerGrp:]))
	descSize := int64(32)
	if le.Uint32(sb[sbIncompat:])&incompat64Bit != 0 {
		descSize = int64(le.Uint16(sb[sbDescSize:]))
	}
	gdt := bs // group descriptors: the block after the superblock's
	if bs == 1024 {
		gdt = 2048
	}
	desc := make([]byte, descSize)
	if _, err := fs.ReadAt(desc, gdt+(inum-1)/ipg*descSize); err != nil {
		return nil, err
	}
	table := int64(le.Uint32(desc[8:]))
	if descSize >= 64 {
		table |= int64(le.Uint32(desc[0x28:])) << 32
	}
	inode := make([]byte, 160)
	isz := int64(le.Uint16(sb[sbInodeSize:]))
	if _, err := fs.ReadAt(inode, table*bs+(inum-1)%ipg*isz); err != nil {
		return nil, err
	}
	ext := inode[0x28:]
	if le.Uint16(ext) != 0xf30a || le.Uint16(ext[6:]) != 0 { // extents, all in the inode
		return nil, errJournal
	}
	var blocks []int64
	for i := range int(le.Uint16(ext[2:])) {
		e := ext[12+12*i:]
		logical := int64(le.Uint32(e))
		n := int64(le.Uint16(e[4:]))
		if n > 32768 { // uninitialized extent
			n -= 32768
		}
		start := int64(le.Uint16(e[6:]))<<32 | int64(le.Uint32(e[8:]))
		for k := range n {
			for int64(len(blocks)) < logical+k {
				blocks = append(blocks, -1)
			}
			blocks = append(blocks, start+k)
		}
	}
	if len(blocks) == 0 {
		return nil, errJournal
	}
	return blocks, nil
}

type journal struct {
	fs     fsImage
	bs     int64
	blocks []int64

	first, maxlen int64
	incompat      uint32
	seed          uint32 // checksum seed, from the journal's UUID
}

func (j *journal) csum() bool { return j.incompat&jIncompatCsum3 != 0 }

func (j *journal) read(n int64) ([]byte, error) {
	if n < 0 || n >= int64(len(j.blocks)) || j.blocks[n] < 0 {
		return nil, errJournal
	}
	b := make([]byte, j.bs)
	if _, err := j.fs.ReadAt(b, j.blocks[n]*j.bs); err != nil {
		return nil, err
	}
	return b, nil
}

// next is the journal block after n, wrapping around the log.
func (j *journal) next(n int64) int64 {
	if n+1 >= j.maxlen {
		return j.first
	}
	return n + 1
}

// csumAt checks the checksum stored at off in b, computed with it zeroed.
func (j *journal) csumAt(b []byte, off int) bool {
	if !j.csum() {
		return true
	}
	c := make([]byte, len(b))
	copy(c, b)
	want := binary.BigEndian.Uint32(c[off:])
	binary.BigEndian.PutUint32(c[off:], 0)
	return crc32c(j.seed, c) == want
}

// tailOK checks a descriptor or revoke block's tail checksum.
func (j *journal) tailOK(b []byte) bool { return j.csumAt(b, len(b)-4) }

// commitOK checks a commit block's checksum.
func (j *journal) commitOK(b []byte) bool { return j.csumAt(b, 16) }

// dataOK checks a logged block against its tag's checksum.
func (j *journal) dataOK(seq uint32, tg tag, b []byte) bool {
	if !j.csum() {
		return true
	}
	s := make([]byte, 4)
	binary.BigEndian.PutUint32(s, seq)
	return crc32c(crc32c(j.seed, s), b) == tg.csum
}

func (j *journal) tagSize() int64 {
	if j.csum() {
		return 16
	}
	if j.incompat&jIncompat64Bit != 0 {
		return 12
	}
	return 8
}

// tag is a block a descriptor logs: where it goes, its flags, its checksum.
type tag struct {
	target int64
	flags  uint32
	csum   uint32
}

func (j *journal) tags(desc []byte) []tag {
	be := binary.BigEndian
	var tags []tag
	end := j.bs
	if j.csum() {
		end -= 4 // descriptor tail checksum
	}
	for off := int64(12); off+j.tagSize() <= end; {
		t := desc[off:]
		tg := tag{target: int64(be.Uint32(t))}
		if j.csum() {
			tg.flags = be.Uint32(t[4:])
			tg.csum = be.Uint32(t[12:])
		} else {
			tg.flags = uint32(be.Uint16(t[6:]))
		}
		if j.incompat&jIncompat64Bit != 0 {
			tg.target |= int64(be.Uint32(t[8:])) << 32
		}
		tags = append(tags, tg)
		off += j.tagSize()
		if tg.flags&jFlagSameUUID == 0 {
			off += 16
		}
		if tg.flags&jFlagLastTag != 0 {
			break
		}
	}
	return tags
}

// replay runs jbd2's passes: find the committed transactions and the blocks
// they revoke, then write the logged blocks over the fs. Like the kernel
// and e2fsck, a commit with a bad checksum ends the log, and a logged block
// with a bad checksum is skipped.
func (j *journal) replay() error {
	be := binary.BigEndian
	jsb, err := j.read(0)
	if err != nil {
		return err
	}
	if be.Uint32(jsb) != jMagic || be.Uint32(jsb[0xc:]) != uint32(j.bs) {
		return errJournal
	}
	switch be.Uint32(jsb[4:]) {
	case jSuperblockV1:
	case jSuperblockV2:
		j.incompat = be.Uint32(jsb[0x28:])
	default:
		return errJournal
	}
	// Only what the camera's journal uses, and what is replayed right here.
	if j.incompat&^(jIncompatRev|jIncompat64Bit|jIncompatCsum3) != 0 {
		return errJournal
	}
	if j.csum() {
		if jsb[0x50] != jCsumCrc32c || !j.superblockOK(jsb) {
			return errJournal
		}
		j.seed = crc32c(^uint32(0), jsb[0x30:0x40]) // journal UUID
	}
	j.maxlen = int64(be.Uint32(jsb[0x10:]))
	j.first = int64(be.Uint32(jsb[0x14:]))
	if j.maxlen > int64(len(j.blocks)) || j.first < 1 || j.first >= j.maxlen {
		return errJournal
	}
	seq := be.Uint32(jsb[0x18:])
	if start := int64(be.Uint32(jsb[0x1c:])); start != 0 {
		revoked := map[int64]uint32{}
		end, err := j.pass(start, seq, nil, revoked)
		if err != nil {
			return err
		}
		if _, err := j.pass(start, seq, j.writeTags(revoked), nil); err != nil {
			return err
		}
		seq = end + 1 // as jbd2 and e2fsck: one past, to be safe
	}

	// Empty log: start 0, sequence past the transactions replayed.
	be.PutUint32(jsb[0x18:], seq)
	be.PutUint32(jsb[0x1c:], 0)
	if j.csum() {
		be.PutUint32(jsb[0xfc:], 0)
		be.PutUint32(jsb[0xfc:], crc32c(^uint32(0), jsb[:jSuperblockLen]))
	}
	_, err = j.fs.WriteAt(jsb, j.blocks[0]*j.bs)
	return err
}

// superblockOK checks the journal superblock's own checksum.
func (j *journal) superblockOK(jsb []byte) bool {
	c := make([]byte, jSuperblockLen)
	copy(c, jsb)
	want := binary.BigEndian.Uint32(c[0xfc:])
	binary.BigEndian.PutUint32(c[0xfc:], 0)
	return crc32c(^uint32(0), c) == want
}

// tidGEQ compares transaction ids, which wrap around.
func tidGEQ(a, b uint32) bool { return int32(a-b) >= 0 }

// pass walks the committed transactions from start, calling onDesc (when
// not nil) for each descriptor block of a committed transaction, and
// filling revoked (when not nil) with each revoked block's latest
// transaction. It returns the sequence after the last committed one.
func (j *journal) pass(start int64, seq uint32, onDesc func(seq uint32, n int64, desc []byte) error, revoked map[int64]uint32) (uint32, error) {
	be := binary.BigEndian
	type pending struct {
		n    int64
		desc []byte
	}
	var descs []pending
	var revokes []int64
	n := start
	for range j.maxlen {
		b, err := j.read(n)
		if err != nil {
			return 0, err
		}
		if be.Uint32(b) != jMagic || be.Uint32(b[8:]) != seq {
			return seq, nil // end of the log; an uncommitted transaction is dropped
		}
		switch be.Uint32(b[4:]) {
		case jDescriptor:
			if !j.tailOK(b) {
				return 0, errJournal
			}
			descs = append(descs, pending{n, b})
			for range j.tags(b) {
				n = j.next(n)
			}
		case jRevoke:
			if !j.tailOK(b) {
				return 0, errJournal
			}
			count := int64(be.Uint32(b[12:]))
			size := int64(4)
			if j.incompat&jIncompat64Bit != 0 {
				size = 8
			}
			for off := int64(16); off+size <= count && off+size <= j.bs; off += size {
				if size == 8 {
					revokes = append(revokes, int64(be.Uint64(b[off:])))
				} else {
					revokes = append(revokes, int64(be.Uint32(b[off:])))
				}
			}
		case jCommit:
			if !j.commitOK(b) {
				return seq, nil // a torn commit ends the log
			}
			if onDesc != nil {
				for _, d := range descs {
					if err := onDesc(seq, d.n, d.desc); err != nil {
						return 0, err
					}
				}
			}
			if revoked != nil {
				for _, r := range revokes {
					if old, ok := revoked[r]; !ok || tidGEQ(seq, old) {
						revoked[r] = seq
					}
				}
			}
			descs, revokes = nil, nil
			seq++
		default:
			return 0, errJournal
		}
		n = j.next(n)
	}
	return 0, errJournal // a log that never ends
}

// writeTags writes the blocks a descriptor logs over the fs, except those
// revoked in this transaction or a later one, or failing their checksum.
func (j *journal) writeTags(revoked map[int64]uint32) func(uint32, int64, []byte) error {
	return func(seq uint32, n int64, desc []byte) error {
		for _, tg := range j.tags(desc) {
			n = j.next(n)
			if r, ok := revoked[tg.target]; ok && tidGEQ(r, seq) {
				continue
			}
			b, err := j.read(n)
			if err != nil {
				return err
			}
			// The checksum covers the block as logged, before unescaping.
			if !j.dataOK(seq, tg, b) {
				continue
			}
			// A logged block starting with the journal magic is stored with
			// it zeroed.
			if tg.flags&jFlagEscape != 0 {
				binary.BigEndian.PutUint32(b, jMagic)
			}
			if _, err := j.fs.WriteAt(b, tg.target*j.bs); err != nil {
				return err
			}
		}
		return nil
	}
}
