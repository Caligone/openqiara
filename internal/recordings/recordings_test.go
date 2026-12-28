package recordings

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestErase(t *testing.T) {
	media := t.TempDir()
	f := &Folder{Path: filepath.Join(media, "720p")}
	if f.SizeMB() != 0 || f.Erase() != nil {
		t.Error("no recordings: a size or an error")
	}

	kept := filepath.Join(media, "hlcamd", "hlcamd")
	write(t, kept, 1_000_000)
	write(t, filepath.Join(f.Path, "333810", "1.m4s"), 2_000_000)
	write(t, filepath.Join(f.Path, "index.json"), 1_000_000)
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(f.Path, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	f = &Folder{Path: f.Path}
	if got := f.SizeMB(); got != 3 {
		t.Errorf("%d MB, want 3", got)
	}
	if err := f.Erase(); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(f.Path); err != nil || len(left) != 0 || f.SizeMB() != 0 {
		t.Errorf("left %v (%v), %d MB", left, err, f.SizeMB())
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the rest of the card: %v", err)
	}
}

// A folder that is a link is left alone, and what it points to.
func TestEraseNotThroughALink(t *testing.T) {
	media := t.TempDir()
	kept := filepath.Join(media, "kept", "file")
	write(t, kept, 10)
	f := &Folder{Path: filepath.Join(media, "720p")}
	if err := os.Symlink(filepath.Dir(kept), f.Path); err != nil {
		t.Fatal(err)
	}
	if err := f.Erase(); err == nil {
		t.Error("erased through a link")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error(err)
	}
}
