// Package satellite is what a hub camera and its satellite cameras tell each
// other (#96).
//
// The hub starts, over the radio, whose frames the MCUs encrypt: a Link, its
// address on the network and a key drawn for that camera. The satellite then
// announces itself over HTTP, signed with that key, every AnnounceEvery, and
// gets back the Settings it shares with the hub. A hub that no longer hears a
// satellite (its own address changed) sends the link again.
package satellite

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/netip"
	"time"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/health"
)

const (
	// AnnouncePath is where a satellite announces itself on the hub:
	// POST an Announce, get Settings, both signed (Exchange).
	AnnouncePath  = "/api/v1/satellites/announce"
	AnnounceEvery = time.Minute
	// AnnounceTimeout is when the hub counts a satellite as gone.
	AnnounceTimeout = 3*AnnounceEvery + AnnounceEvery/2
)

// Key authenticates one satellite to its hub.
type Key [16]byte

func (k Key) String() string { return hex.EncodeToString(k[:]) }

// ParseKey is the inverse of String.
func ParseKey(s string) (Key, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(Key{}) {
		return Key{}, errors.New("satellite: not a key")
	}
	return Key(b), nil
}

// Link is what the hub sends over the radio.
type Link struct {
	Hub netip.AddrPort // IPv4
	Key Key
}

// linkMagic starts a link: the vendor's messages on that channel start with
// 0x04, 0x06, 0x0c or 0x0d.
var linkMagic = []byte{'O', 'Q', 1}

const linkLen = 3 + 4 + 2 + 16

// Marshal encodes the link: magic, IPv4, port (little endian), key.
func (l Link) Marshal() []byte {
	ip := l.Hub.Addr().As4()
	b := append(bytes.Clone(linkMagic), ip[:]...)
	b = binary.LittleEndian.AppendUint16(b, l.Hub.Port())
	return append(b, l.Key[:]...)
}

// ParseLink decodes a link.
func ParseLink(b []byte) (Link, error) {
	if len(b) != linkLen || !bytes.HasPrefix(b, linkMagic) {
		return Link{}, errors.New("satellite: not a link")
	}
	l := Link{Hub: netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[3:7])), binary.LittleEndian.Uint16(b[7:9]))}
	copy(l.Key[:], b[9:])
	return l, nil
}

// Announce is what a satellite tells its hub.
type Announce struct {
	Version string `json:"version"`
	// ShutterOpen: the radio tells each move, but not a hub that was down.
	ShutterOpen bool `json:"shutter_open"`
	// Human and Pet: one is in sight. A change is announced at once.
	Human bool `json:"human"`
	Pet   bool `json:"pet"`
	// Air and Health are its last readings, nil before the first.
	Air    *airquality.Air `json:"air,omitempty"`
	Health *health.Health  `json:"health,omitempty"`
}

// Settings is what a satellite shares with its hub.
type Settings struct {
	Name           string `json:"name"`
	HomeKitEnabled bool   `json:"homekit_enabled"`
	HomeKitPin     string `json:"homekit_pin,omitempty"`
	// AdminPasswordHash protects the satellite's video as the hub's; empty,
	// no password.
	AdminPasswordHash string `json:"admin_password_hash,omitempty"`
	// Release is the one the hub runs, for the satellite to install: ""
	// while the hub tries it itself, or runs a local build. MayReboot: the
	// alarm is disarmed.
	Release   string `json:"release,omitempty"`
	MayReboot bool   `json:"may_reboot"`
	// EraseRecordings: the user asked for the vendor app's videos to go.
	EraseRecordings bool `json:"erase_recordings,omitempty"`
}
