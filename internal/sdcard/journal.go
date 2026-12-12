package sdcard

import (
	"encoding/binary"
	"errors"
	"fmt"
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

// jbd2 fields, big endian.
const (
	jMagic         = 0xc03b3998
	jDescriptor    = 1
	jCommit        = 2
	jSuperblockV1  = 3
	jSuperblockV2  = 4
	jRevoke        = 5
	jIncompat64Bit = 0x2
	jIncompatCsum2 = 0x8
	jIncompatCsum3 = 0x10
	jIncompatFast  = 0x20
	jFlagEscape    = 0x1
	jFlagSameUUID  = 0x2
	jFlagLastTag   = 0x8
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// crc32c as ext4 and jbd2 compute it: seed ~0, no final inversion.
func crc32c(b []byte) uint32 { return ^crc32.Checksum(b, castagnoli) }

// fsImage is an ext4 filesystem in a file.
type fsImage interface {
	io.ReaderAt
	io.WriterAt
}

// replayJournal replays the ext4 journal of fs, if it needs it, then marks
// the fs clean. It refuses what it does not know (fast commits, a journal
// in an extent tree) rather than guess.
func replayJournal(fs fsImage) error {
	sb := make([]byte, 1024)
	if _, err := fs.ReadAt(sb, sbOffset); err != nil {
		return err
	}
	le := binary.LittleEndian
	if le.Uint32(sb[sbIncompat:])&incompatRecover == 0 {
		return nil
	}
	if le.Uint32(sb[sbRoCompat:])&roCompatCsum != 0 && le.Uint32(sb[sbChecksum:]) != crc32c(sb[:sbChecksum]) {
		return errors.New("superbloc du système corrompu")
	}
	bs := int64(1024) << le.Uint32(sb[sbLogBlockSize:])

	jblocks, err := journalExtents(fs, sb, bs)
	if err != nil {
		return err
	}
	j := &journal{fs: fs, bs: bs, blocks: jblocks}
	if err := j.replay(); err != nil {
		return fmt.Errorf("rejeu du journal : %w", err)
	}

	// Re-read: the replay may have rewritten the superblock itself.
	if _, err := fs.ReadAt(sb, sbOffset); err != nil {
		return err
	}
	le.PutUint32(sb[sbIncompat:], le.Uint32(sb[sbIncompat:])&^incompatRecover)
	if le.Uint32(sb[sbRoCompat:])&roCompatCsum != 0 {
		le.PutUint32(sb[sbChecksum:], crc32c(sb[:sbChecksum]))
	}
	_, err = fs.WriteAt(sb, sbOffset)
	return err
}

// journalExtents maps the journal inode's blocks: journal block i is at fs
// block result[i].
func journalExtents(fs fsImage, sb []byte, bs int64) ([]int64, error) {
	le := binary.LittleEndian
	inum := int64(le.Uint32(sb[sbJournalInum:]))
	if inum == 0 {
		return nil, errors.New("journal externe non géré")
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
	if le.Uint16(ext) != 0xf30a {
		return nil, errors.New("journal sans extents non géré")
	}
	if le.Uint16(ext[6:]) != 0 {
		return nil, errors.New("journal fragmenté non géré")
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
	return blocks, nil
}

type journal struct {
	fs     fsImage
	bs     int64
	blocks []int64

	first, maxlen int64
	incompat      uint32
}

func (j *journal) read(n int64) ([]byte, error) {
	if n < 0 || n >= int64(len(j.blocks)) || j.blocks[n] < 0 {
		return nil, fmt.Errorf("bloc %d hors du journal", n)
	}
	b := make([]byte, j.bs)
	_, err := j.fs.ReadAt(b, j.blocks[n]*j.bs)
	return b, err
}

// next is the journal block after n, wrapping around the log.
func (j *journal) next(n int64) int64 {
	if n+1 >= j.maxlen {
		return j.first
	}
	return n + 1
}

func (j *journal) tagSize() int64 {
	if j.incompat&jIncompatCsum3 != 0 {
		return 16
	}
	size := int64(8)
	if j.incompat&jIncompat64Bit != 0 {
		size += 4
	}
	return size
}

// tag is a block a descriptor logs: where it goes, and its flags.
type tag struct {
	target int64
	flags  uint32
}

func (j *journal) tags(desc []byte) []tag {
	be := binary.BigEndian
	var tags []tag
	end := j.bs
	if j.incompat&(jIncompatCsum2|jIncompatCsum3) != 0 {
		end -= 4 // descriptor tail checksum
	}
	for off := int64(12); off+j.tagSize() <= end; {
		t := desc[off:]
		var tg tag
		tg.target = int64(be.Uint32(t))
		if j.incompat&jIncompatCsum3 != 0 {
			tg.flags = be.Uint32(t[4:])
			if j.incompat&jIncompat64Bit != 0 {
				tg.target |= int64(be.Uint32(t[8:])) << 32
			}
		} else {
			tg.flags = uint32(be.Uint16(t[6:]))
			if j.incompat&jIncompat64Bit != 0 {
				tg.target |= int64(be.Uint32(t[8:])) << 32
			}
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

// replay runs jbd2's three passes: find the committed transactions, collect
// the revoked blocks, write the logged blocks over the fs.
func (j *journal) replay() error {
	be := binary.BigEndian
	jsb, err := j.read(0)
	if err != nil {
		return err
	}
	if be.Uint32(jsb) != jMagic {
		return errors.New("superbloc du journal illisible")
	}
	if t := be.Uint32(jsb[4:]); t != jSuperblockV1 && t != jSuperblockV2 {
		return errors.New("superbloc du journal illisible")
	}
	j.maxlen = int64(be.Uint32(jsb[0x10:]))
	j.first = int64(be.Uint32(jsb[0x14:]))
	seq := be.Uint32(jsb[0x18:])
	start := int64(be.Uint32(jsb[0x1c:]))
	if be.Uint32(jsb[4:]) == jSuperblockV2 {
		j.incompat = be.Uint32(jsb[0x28:])
	}
	if j.incompat&jIncompatFast != 0 {
		return errors.New("journal à fast commits non géré")
	}
	if start != 0 {
		revoked := map[int64]uint32{}
		end, err := j.pass(start, seq, func(uint32, int64, []byte) error { return nil }, revoked)
		if err != nil {
			return err
		}
		if _, err := j.pass(start, seq, func(s uint32, n int64, desc []byte) error {
			return j.writeTags(s, n, desc, revoked)
		}, nil); err != nil {
			return err
		}
		seq = end + 1 // as jbd2 and e2fsck: one past, to be safe
	}

	// Empty log: start 0, sequence past the transactions replayed.
	be.PutUint32(jsb[0x18:], seq)
	be.PutUint32(jsb[0x1c:], 0)
	if j.incompat&(jIncompatCsum2|jIncompatCsum3) != 0 {
		be.PutUint32(jsb[0xfc:], 0)
		be.PutUint32(jsb[0xfc:], crc32c(jsb[:0x400]))
	}
	_, err = j.fs.WriteAt(jsb, j.blocks[0]*j.bs)
	return err
}

// pass walks the committed transactions from start, calling onDesc for each
// descriptor block of a committed transaction, and filling revoked (when
// not nil) with each revoked block's latest transaction. It returns the
// sequence after the last committed transaction.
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
			descs = append(descs, pending{n, b})
			for range j.tags(b) {
				n = j.next(n)
			}
		case jRevoke:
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
			for _, d := range descs {
				if err := onDesc(seq, d.n, d.desc); err != nil {
					return 0, err
				}
			}
			if revoked != nil {
				for _, r := range revokes {
					revoked[r] = seq
				}
			}
			descs, revokes = nil, nil
			seq++
		default:
			return 0, fmt.Errorf("bloc de journal de type inconnu %d", be.Uint32(b[4:]))
		}
		n = j.next(n)
	}
	return 0, errors.New("journal sans fin")
}

// writeTags writes the blocks a descriptor logs over the fs, except those
// revoked in this transaction or a later one.
func (j *journal) writeTags(seq uint32, n int64, desc []byte, revoked map[int64]uint32) error {
	for _, tg := range j.tags(desc) {
		n = j.next(n)
		if r, ok := revoked[tg.target]; ok && r >= seq {
			continue
		}
		b, err := j.read(n)
		if err != nil {
			return err
		}
		// A logged block starting with the journal magic is stored with it
		// zeroed.
		if tg.flags&jFlagEscape != 0 {
			binary.BigEndian.PutUint32(b, jMagic)
		}
		if _, err := j.fs.WriteAt(b, tg.target*j.bs); err != nil {
			return err
		}
	}
	return nil
}
