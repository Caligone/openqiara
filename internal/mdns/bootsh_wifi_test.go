package mdns

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBootKeepsTheWifiDriver plays the wifi block of camera_boot.sh on the
// vendor's job file: only the line that loads the driver again goes, once,
// and a file that is not the known one stays as it is.
func TestBootKeepsTheWifiDriver(t *testing.T) {
	boot, err := os.ReadFile("../../scripts/camera_boot.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(boot), "# --- wifi begin")
	block, _, ok2 := strings.Cut(block, "# --- wifi end")
	if !ok || !ok2 {
		t.Fatal("wifi markers not found in camera_boot.sh")
	}
	const head = "require \"hlconnman\"\n\nevent = {\n  boot = start,\n"
	for _, tc := range []struct{ name, in, want, mounts string }{
		{"the vendor's", head + "  ssh_error = restart\n}\n", head + "}\n", "rw ro"},
		{"done already", head + "}\n", head + "}\n", ""},
		{"another layout", "event = { ssh_error = restart }\n", "event = { ssh_error = restart }\n", ""},
		{"nothing would start it", "event = {\n  ssh_error = restart\n}\n", "event = {\n  ssh_error = restart\n}\n", "rw ro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			job, tmp := filepath.Join(dir, "hlconnman"), filepath.Join(dir, "new")
			if err := os.WriteFile(job, []byte(tc.in), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sh", "-c", `mount() { printf '%s ' "${2#remount,}"; }; sync() { :; }`+"\n#"+block+"wifi_keep_driver")
			cmd.Env = append(os.Environ(), "HLCONNMAN="+job, "HLCONNMAN_NEW="+tmp)
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.mounts {
				t.Errorf("mounts %q (%v), want %q", out, err, tc.mounts)
			}
			if got, _ := os.ReadFile(job); string(got) != tc.want {
				t.Errorf("job file:\n%s\nwant:\n%s", got, tc.want)
			}
			if _, err := os.Stat(tmp); err == nil {
				t.Error("the copy was left behind")
			}
		})
	}
}
