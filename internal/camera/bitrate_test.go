package camera

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFlag: set, read back, and cleared, each twice over.
func TestFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flag")
	for _, on := range []bool{false, true, true, false, false} {
		if err := setFlag(path, on); err != nil {
			t.Fatalf("setFlag(%v): %v", on, err)
		}
		if got, err := readFlag(path); err != nil || got != on {
			t.Errorf("readFlag = %v, %v, want %v", got, err, on)
		}
	}
}

// TestBootReadsHighBitrate: boot.sh looks for the file written here.
func TestBootReadsHighBitrate(t *testing.T) {
	b, err := os.ReadFile("../../scripts/camera_boot.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "[ -f "+highBitrateFile+" ]") {
		t.Errorf("camera_boot.sh does not read %s", highBitrateFile)
	}
}
