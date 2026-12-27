package camera

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestResumerShutterClosed: while the shutter is closed, a viewer's
// request (a stream that never moved) resumes nothing: the streams stay
// paused (#50).
func TestResumerShutterClosed(t *testing.T) {
	r := NewHlcamdResumer(func() time.Time { return time.Time{} }, 0, 0, nil)
	r.closed.Store(true)
	if r.ResumeIfStale(context.Background()) {
		t.Error("streams resumed with the shutter closed")
	}
	if err := r.ForceResume(context.Background()); err == nil {
		t.Error("forced resume with the shutter closed")
	}
}

// TestResumerOnDead: a picture that resuming does not bring back is told
// after 5 min of it being watched for, not before, and not for nothing.
func TestResumerOnDead(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	now, frame := t0, time.Time{}
	dead := 0
	// A cooldown that never ends: no fbxbusctl here.
	r := NewHlcamdResumer(func() time.Time { return frame }, 10*time.Second, 1<<62, nil)
	r.lastCall.Store(1)
	r.now = func() time.Time { return now }
	r.OnDead = func() { dead++ }
	check := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); now = now.Add(5 * time.Second) {
			r.ResumeIfStale(context.Background())
		}
	}
	want := func(step string, n int) {
		t.Helper()
		if dead != n {
			t.Errorf("%s: told %d times, want %d", step, dead, n)
		}
	}
	check(4 * time.Minute)
	want("4 min without a picture", 0)
	now = now.Add(9 * time.Hour) // nobody watches
	check(30 * time.Second)
	want("another 30 s, hours later", 0)
	check(time.Minute)
	want("5 min in all", 1)
	check(4 * time.Minute)
	want("told once", 1)
	frame = now
	check(5 * time.Second)
	check(4 * time.Minute)
	want("a picture in between", 1)
	r.closed.Store(true)
	check(time.Hour)
	want("shutter closed", 1)
}

// TestResumerFrozenHlcamd: a frozen hlcamd never answers fbxbusctl; the call
// ends all the same, or nothing would count the time without a picture
// (seen on hardware, #139).
func TestResumerFrozenHlcamd(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fbxbusctl"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r := NewHlcamdResumer(func() time.Time { return time.Time{} }, 0, 0, nil)
	r.timeout = 100 * time.Millisecond
	start := time.Now()
	if !r.ResumeIfStale(context.Background()) {
		t.Error("no resume issued")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("held for %s", d)
	}
}
