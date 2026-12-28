package health

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("MemTotal:  129136 kB\nMemAvailable:   65300 kB\nTemperature 61\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"MemAvailable:": 65300, "Temperature": 61} {
		if got, err := field(path, name); err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", name, got, err, want)
		}
	}
	if _, err := field(path, "btime"); err == nil {
		t.Error("a missing field was read")
	}
}

func TestPercent(t *testing.T) {
	// The first: /data of a camera, 2026-12-28.
	for _, tc := range []struct {
		used, free uint64
		want       int
	}{{9248, 6672, 59}, {35, 2500, 2}, {0, 10, 0}, {10, 0, 100}, {0, 0, 0}} {
		if got := percent(tc.used, tc.free); got != tc.want {
			t.Errorf("%d/%d: %d %%, want %d", tc.used, tc.free, got, tc.want)
		}
	}
}

// TestLeftOut: what was not read, and a boot time from before the clock was
// set, are not told as zeros.
func TestLeftOut(t *testing.T) {
	b, err := json.Marshal(Health{CPUTemp: 61, BootedAt: bootTime(37)})
	if err != nil || string(b) != `{"cpu_temp":61}` {
		t.Errorf("%s %v", b, err)
	}
	b, _ = json.Marshal(Health{BootedAt: bootTime(1798462990)})
	if string(b) != `{"booted_at":"2026-12-28T13:03:10Z"}` {
		t.Errorf("%s", b)
	}
}
