// Package health reads how the camera itself is doing.
package health

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/caligone/openqiara/internal/recordings"
)

// Health is a reading. A field that could not be read is left out.
type Health struct {
	CPUTemp   int       `json:"cpu_temp,omitempty"`   // °C
	MemoryMB  int       `json:"memory_mb,omitempty"`  // memory a program can still get
	DataUsed  int       `json:"data_used,omitempty"`  // %, the config and openqiarad
	MediaUsed int       `json:"media_used,omitempty"` // %, the rest of the card
	BootedAt  time.Time `json:"booted_at,omitzero"`
	// OldRecordingsMB is what the vendor app's videos take on the card.
	OldRecordingsMB int `json:"old_recordings_mb,omitempty"`
}

// Read reads what it can; the error tells what it could not.
func Read() (Health, error) {
	var h Health
	var errs [5]error
	h.OldRecordingsMB = recordings.Card.SizeMB() // first: it waits for an erasing to end, the card's use changes then
	h.CPUTemp, errs[0] = field("/sys/class/mstar/msys/TEMP_R", "Temperature")
	h.MemoryMB, errs[1] = field("/proc/meminfo", "MemAvailable:")
	h.MemoryMB /= 1024
	h.DataUsed, errs[2] = used("/data")
	h.MediaUsed, errs[3] = used("/media")
	var btime int
	btime, errs[4] = field("/proc/stat", "btime")
	h.BootedAt = bootTime(btime)
	return h, errors.Join(errs[:]...)
}

// bootTime is btime, zero while the camera, which has no clock of its own,
// has not got the time from the network: it starts in 1970.
func bootTime(btime int) time.Time {
	t := time.Unix(int64(btime), 0).UTC()
	if t.Year() < 2020 {
		return time.Time{}
	}
	return t
}

// field reads the number that follows name in a file of "name number" lines.
func field(path, name string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == name {
			return strconv.Atoi(f[1])
		}
	}
	return 0, fmt.Errorf("%s: no %s", path, name)
}

// used is how full a file system is, rounded up, the blocks kept for root
// left out.
func used(path string) (int, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	return percent(s.Blocks-s.Bfree, s.Bavail), nil
}

func percent(used, free uint64) int {
	if used+free == 0 {
		return 0
	}
	return int((used*100 + used + free - 1) / (used + free))
}
