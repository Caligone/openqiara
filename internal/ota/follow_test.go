package ota

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShouldFollow(t *testing.T) {
	for _, tc := range []struct {
		current, hub, failed string
		want                 bool
	}{
		{"v1 (abc, 2026-12-27)", "v2", "", true},
		{"v2 (abc)", "v1", "", true}, // the hub went back
		{"v2 (abc)", "v2", "", false},
		{"v1", "v2", "v2", false},
		{"v1", "v3", "v2", true},
		{"v1", "v2", unknownTag, false},
		{"v1", "", "", false}, // hub on trial, or a local build
		{"dev", "v2", "", false},
	} {
		if got := shouldFollow(tc.current, tc.hub, tc.failed); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestAdoptedTag(t *testing.T) {
	trial := filepath.Join(t.TempDir(), "ota_trial")
	if got := adoptedTag("v1 (abc)", trial); got != "v1" {
		t.Errorf("adopted: %q", got)
	}
	if got := adoptedTag("dev", trial); got != "" {
		t.Errorf("local build: %q", got)
	}
	if err := os.WriteFile(trial, []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := adoptedTag("v1 (abc)", trial); got != "" {
		t.Errorf("on trial: %q", got)
	}
}
