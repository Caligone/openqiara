package web

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// authFixture is a configured password whose slow check takes a second, as
// on the camera, and is counted.
type authFixture struct {
	authCache
	mu          sync.Mutex
	hash, valid string
	slow        int
}

func (f *authFixture) set(hash, valid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hash, f.valid = hash, valid
}

func (f *authFixture) current() (string, func(string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	valid := f.valid
	return f.hash, func(p string) bool {
		time.Sleep(time.Second)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.slow++
		return p == valid
	}
}

// expect checks password, and what it cost: slow checks so far, and seconds.
func (f *authFixture) expect(t *testing.T, password string, want bool, slow int, took time.Duration) {
	t.Helper()
	start := time.Now()
	got := f.check(t.Context(), password, f.current)
	if d := time.Since(start); got != want || f.slow != slow || d != took {
		t.Fatalf("check(%q) = %v, %d slow checks, %v; want %v, %d, %v", password, got, f.slow, d, want, slow, took)
	}
}

// TestAuthCache: the slow check runs once for the right password and once
// for a wrong one sent again and again, then anew once the hash has changed.
func TestAuthCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &authFixture{hash: "h1", valid: "right"}
		f.expect(t, "right", true, 1, time.Second)
		f.expect(t, "right", true, 1, 0)
		f.expect(t, "wrong", false, 2, time.Second)
		f.expect(t, "wrong", false, 2, 0)
		f.expect(t, "right", true, 2, 0) // a wrong one in between changes nothing

		f.set("h2", "new")
		time.Sleep(time.Minute)
		f.expect(t, "right", false, 3, time.Second) // the old password, once changed
		f.expect(t, "right", false, 3, 0)
		f.expect(t, "new", true, 4, 3*time.Second) // after two wrong ones: 2 s more
		f.expect(t, "new", true, 4, 0)

		f.set("", "new") // no hash: never remembered
		f.expect(t, "new", true, 5, time.Second)
		f.expect(t, "new", true, 6, time.Second)
	})
}

// TestAuthCacheGuessing: each wrong password makes the next one wait longer,
// up to authWaitMax. The known one never waits, a new right one ends it.
func TestAuthCacheGuessing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &authFixture{hash: "h", valid: "right"}
		f.expect(t, "right", true, 1, time.Second)
		for i, wait := range []time.Duration{0, 1, 2, 4, 8, 16, 30, 30} {
			f.expect(t, fmt.Sprint("guess", i), false, i+2, (wait+1)*time.Second)
			f.expect(t, "right", true, i+2, 0)
		}

		f.set("h2", "new")
		f.expect(t, "new", true, 10, 31*time.Second)
		f.expect(t, "guess", false, 11, time.Second)
		f.expect(t, "guess again", false, 12, 2*time.Second)
	})
}

// TestAuthCacheOneAtATime: the requests of a page, sent at once with the
// right password, cost one slow check.
func TestAuthCacheOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &authFixture{hash: "h", valid: "right"}
		start := time.Now()
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if !f.check(t.Context(), "right", f.current) {
					t.Error("right password refused")
				}
			})
		}
		wg.Wait()
		if d := time.Since(start); f.slow != 1 || d != time.Second {
			t.Errorf("%d slow checks in %v, want 1 in 1s", f.slow, d)
		}
	})
}

// TestAuthCacheWaitEnds: a client that leaves stops waiting, for the delay or
// for its turn; a password changed during the wait no longer passes.
func TestAuthCacheWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &authFixture{hash: "h", valid: "right"}
		for i := range 6 {
			f.check(t.Context(), fmt.Sprint("guess", i), f.current)
		}
		leave := func() {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			start := time.Now()
			passed := f.check(ctx, "right", f.current)
			if d := time.Since(start); passed || d != 5*time.Second {
				t.Errorf("client gone after 5s: %v after %v", passed, d)
			}
		}
		leave() // 30 s to wait, 25 left

		var wg sync.WaitGroup
		wg.Go(func() {
			time.Sleep(time.Second)
			leave() // the turn is taken
		})
		time.AfterFunc(10*time.Second, func() { f.set("h2", "new") })
		f.expect(t, "right", false, 7, 26*time.Second)
		wg.Wait()
	})
}
