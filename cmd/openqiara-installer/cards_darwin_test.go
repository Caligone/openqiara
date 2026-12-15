package main

import (
	"os"
	"path/filepath"
	"testing"
)

// authopen hands over the file it opened: here one the user may open, so
// without asking for a password.
func TestAuthOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "card.img")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := authOpen(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("AFTER!"), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = f.Close()
	if got, _ := os.ReadFile(path); string(got) != "AFTER!" {
		t.Errorf("file holds %q", got)
	}
}
