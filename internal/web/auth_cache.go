package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"sync"
	"time"
)

// A wrong password makes the next slow check wait: authWait, doubled by
// each wrong one in a row, authWaitMax at most. Whoever tries a dictionary
// gets fewer than 2,900 tries a day, instead of one a second.
const (
	authWait    = time.Second
	authWaitMax = 30 * time.Second
)

// authCache remembers the last admin password that passed. bcrypt takes about
// a second on the camera and Basic auth sends the password with every request:
// a player, which asks for a playlist and a segment every second, could not
// keep up with the live video and took most of a core.
//
// The other passwords are checked one at a time, and wait after a wrong one,
// whoever sent it: behind a proxy, all clients share an address. A client
// whose password is known never waits. The last wrong password is remembered
// too: a client left with an old one would otherwise keep the wait at its
// longest, and a good one out after a restart.
//
// Only keyed digests are kept, in memory, with a key drawn at each start.
// The zero value is ready to use.
type authCache struct {
	once sync.Once
	key  [32]byte
	turn chan struct{} // full during a slow check and the wait before it

	mu    sync.Mutex
	hash  string // the configured hash right and wrong were checked against
	right []byte // the password that passed
	wrong []byte // the last one that did not

	told time.Time // when a refusal was last logged

	// Only touched by the one whose turn it is.
	wait time.Duration // after the last slow check, 0 if it passed
	next time.Time     // no slow check before
}

func (c *authCache) digest(password string) []byte {
	c.once.Do(func() {
		_, _ = rand.Read(c.key[:]) // never fails (crypto/rand)
		c.turn = make(chan struct{}, 1)
	})
	m := hmac.New(sha256.New, c.key[:])
	m.Write([]byte(password))
	return m.Sum(nil)
}

// known tells whether the password of digest mac was checked against hash,
// and whether it passed.
func (c *authCache) known(hash string, mac []byte) (passed, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hash != hash {
		return false, false
	}
	passed = subtle.ConstantTimeCompare(c.right, mac) == 1
	return passed, passed || subtle.ConstantTimeCompare(c.wrong, mac) == 1
}

func (c *authCache) remember(hash string, mac []byte, passed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hash != hash {
		c.hash, c.right, c.wrong = hash, nil, nil
	}
	if passed {
		c.right = mac
	} else {
		c.wrong = mac
	}
}

// refused logs a login that failed, once a minute at most: a client left with
// an old password tries all day, and the card is small.
func (c *authCache) refused(remote string, admin bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.told) < time.Minute {
		return
	}
	c.told = time.Now()
	reason := "wrong password"
	if !admin {
		reason = "the user is not admin"
	}
	slog.Warn("login refused", "from", remote, "reason", reason)
}

// check tells whether password passes. current gives the configured hash and
// the slow check against it; it is asked again after a wait, during which the
// password may have changed. check gives up, and refuses, when ctx ends.
func (c *authCache) check(ctx context.Context, password string, current func() (hash string, verify func(string) bool)) bool {
	hash, verify := current()
	if hash == "" { // a legacy plain password, cheap to check
		return verify(password)
	}
	mac := c.digest(password)
	if passed, known := c.known(hash, mac); known {
		return passed
	}

	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-ctx.Done():
		return false
	}
	// The one before may have been the same: a page sends several requests
	// at once.
	if passed, known := c.known(hash, mac); known {
		return passed
	}
	if wait := time.Until(c.next); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return false
		}
	}

	hash, verify = current()
	passed := verify(password)
	c.remember(hash, mac, passed)
	if passed {
		c.wait, c.next = 0, time.Time{}
	} else {
		c.wait = min(max(2*c.wait, authWait), authWaitMax)
		c.next = time.Now().Add(c.wait)
	}
	return passed
}
