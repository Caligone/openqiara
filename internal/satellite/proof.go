package satellite

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
)

// The hub and a satellite each prove to the other that they hold the key,
// which never goes over the network. An announce is
//
//	Authorization: OpenQiara <key id> <nonce> <proof>
//
// where the proof is an HMAC of the nonce, the hub's last challenge and the
// body. A challenge serves once, so an announce heard on the network is worth
// nothing later; the cameras' clocks, wrong until the network gives the time,
// play no part. The hub answers with the next challenge and its own proof, on
// the same nonce: only the hub, and only for this announce, can have made it.
// Without the right challenge (one of the two has restarted), it answers 401
// with the one to use.
//
// The body itself is signed, not hidden.
const (
	proofScheme     = "OpenQiara"
	ChallengeHeader = "OpenQiara-Challenge"
	ProofHeader     = "OpenQiara-Proof"
)

// prove signs body. what tells the two directions apart: one side's proof
// must not pass for the other's.
func prove(k Key, what, nonce, challenge string, body []byte) string {
	h := hmac.New(sha256.New, k[:])
	fmt.Fprintf(h, "%s\n%s\n%s\n", what, nonce, challenge)
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func same(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// id names the key without giving it away.
func (k Key) id() string { return prove(k, "id", "", "", nil)[:16] }

// SessionKey signs the cookie with which the hub enters the satellite's web
// server for someone it has let in itself (web.Guard). Both work it out.
func (k Key) SessionKey() string { return prove(k, "session", "", "", nil) }

func random() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// Exchange is one announce, seen from either side.
type Exchange struct {
	key   Key
	nonce string
}

// NewExchange starts an announce, on the satellite, and returns its
// Authorization header.
func NewExchange(k Key, challenge string, body []byte) (e Exchange, authorization string) {
	e = Exchange{key: k, nonce: random()}
	return e, strings.Join([]string{proofScheme, k.id(), e.nonce, prove(k, "announce", e.nonce, challenge, body)}, " ")
}

// Key is the satellite's.
func (e Exchange) Key() Key { return e.key }

// Prove signs the hub's answer.
func (e Exchange) Prove(body []byte) string { return prove(e.key, "settings", e.nonce, "", body) }

// FromHub tells whether body comes from the hub, in answer to this announce.
func (e Exchange) FromHub(proof string, body []byte) bool { return same(proof, e.Prove(body)) }

// Challenges is the hub's side: what each satellite has to answer next.
type Challenges struct {
	mu   sync.Mutex
	next map[Key]string
}

// Check finds which of keys made an announce. challenge is the one that
// satellite has to use next, ok or not; "" when the key is none of them.
func (c *Challenges) Check(keys []Key, authorization string, body []byte) (e Exchange, challenge string, ok bool) {
	f := strings.Fields(authorization)
	if len(f) != 4 || f[0] != proofScheme {
		return e, "", false
	}
	for _, k := range keys {
		if k.id() != f[1] {
			continue
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		want := c.next[k]
		ok = want != "" && same(f[3], prove(k, "announce", f[2], want, body))
		if ok || want == "" {
			if c.next == nil {
				c.next = map[Key]string{}
			}
			c.next[k] = random()
		}
		return Exchange{key: k, nonce: f[2]}, c.next[k], ok
	}
	return e, "", false
}
