package web

import "testing"

// TestAuthCache: the slow check runs once for the right password, every time
// for a wrong one, and again once the configured hash has changed.
func TestAuthCache(t *testing.T) {
	var c authCache
	valid, slow := "right", 0
	verify := func(p string) bool { slow++; return p == valid }
	expect := func(hash, password string, want bool, wantSlow int) {
		t.Helper()
		if got := c.check(hash, password, verify); got != want || slow != wantSlow {
			t.Fatalf("check(%q, %q) = %v after %d slow checks, want %v after %d", hash, password, got, slow, want, wantSlow)
		}
	}

	expect("h1", "wrong", false, 1)
	expect("h1", "right", true, 2)
	expect("h1", "right", true, 2)
	expect("h1", "wrong", false, 3)
	expect("h1", "wrong", false, 4)
	expect("h1", "right", true, 4) // a wrong one in between changes nothing

	valid = "new"
	expect("h2", "right", false, 5) // the old password, once changed
	expect("h2", "new", true, 6)
	expect("h2", "new", true, 6)

	expect("", "new", true, 7) // no hash: never remembered
	expect("", "new", true, 8)
}
