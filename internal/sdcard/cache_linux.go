package sdcard

import "golang.org/x/sys/unix"

// dropCache makes the next reads come from the card: Linux keeps what was
// just written to a block device in memory, synced or not. The pages must
// be synced first.
func dropCache(card Card) {
	if f, ok := card.(interface{ Fd() uintptr }); ok {
		_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
	}
}
