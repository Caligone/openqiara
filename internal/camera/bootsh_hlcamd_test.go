package camera

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBootPatchesHlcamd plays the hlcamd block of camera_boot.sh on a file
// of the same layout: two bytes of the copy change, and the original runs
// whenever something is off.
func TestBootPatchesHlcamd(t *testing.T) {
	boot, err := os.ReadFile("../../scripts/camera_boot.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(boot), "# --- hlcamd begin")
	block, _, ok2 := strings.Cut(block, "# --- hlcamd end")
	if !ok || !ok2 {
		t.Fatal("hlcamd markers not found in camera_boot.sh")
	}

	original := bytes.Repeat([]byte{0x1a}, 200_000)
	want := bytes.Clone(original)
	want[0x26162], want[0x261a3] = 0xb6, 0xba // vmov.f32 #0.5, blt
	sum := func(b []byte) string { h := md5.Sum(b); return hex.EncodeToString(h[:]) }

	dir := t.TempDir()
	bin, cp := filepath.Join(dir, "hlcamd"), filepath.Join(dir, "media", "hlcamd")
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(name, b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(step, path string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", "#"+block+"hlcamd_path")
		cmd.Env = append(os.Environ(), "HLCAMD="+bin, "HLCAMD_COPY="+cp, "HLCAMD_MD5="+sum(original), "HLCAMD_COPY_MD5="+sum(want))
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != path {
			t.Errorf("%s: runs %q (%v), want %q", step, got, err, path)
		}
	}

	write(bin, original)
	runs("first boot", cp)
	if got, _ := os.ReadFile(cp); !bytes.Equal(got, want) {
		t.Error("the copy is not the original with two bytes changed")
	}
	if fi, err := os.Stat(cp); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("copy: %v %v", fi, err)
	}
	runs("next boot", cp)
	write(cp, original[:1000]) // cut short by a power loss
	runs("damaged copy", cp)
	write(cp+".failed", nil)
	runs("copy failed to start", bin)
	runs("the boot after", cp)

	write(bin, append(original, 0)) // another hlcamd
	write(cp, nil)
	runs("unknown hlcamd", bin)
	if left, _ := filepath.Glob(cp + ".new"); left != nil {
		t.Errorf("left behind: %v", left)
	}
}
