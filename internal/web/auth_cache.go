package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"sync"
)

// authCache remembers the last admin password that passed. bcrypt takes about
// a second on the camera and Basic auth sends the password with every request:
// a player, which asks for a playlist and a segment every second, could not
// keep up with the live video and took most of a core.
//
// Only a keyed digest is kept, in memory, with a key drawn at each start. A
// wrong password is never remembered: it costs a full bcrypt every time.
// The zero value is ready to use.
type authCache struct {
	once sync.Once
	key  [32]byte

	mu   sync.Mutex
	hash string // the configured hash the password passed against
	mac  []byte
}

func (c *authCache) digest(password string) []byte {
	c.once.Do(func() { _, _ = rand.Read(c.key[:]) }) // never fails (crypto/rand)
	m := hmac.New(sha256.New, c.key[:])
	m.Write([]byte(password))
	return m.Sum(nil)
}

// check tells whether password passes against hash, asking verify, the slow
// way, unless it is the one that just did. A changed hash forgets it.
func (c *authCache) check(hash, password string, verify func(string) bool) bool {
	if hash == "" { // a legacy plain password, cheap to check
		return verify(password)
	}
	mac := c.digest(password)
	c.mu.Lock()
	known := c.hash == hash && subtle.ConstantTimeCompare(c.mac, mac) == 1
	c.mu.Unlock()
	if known {
		return true
	}
	if !verify(password) {
		return false
	}
	c.mu.Lock()
	c.hash, c.mac = hash, mac
	c.mu.Unlock()
	return true
}
