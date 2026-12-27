package satellite

import (
	"net/netip"
	"testing"
)

func TestLink(t *testing.T) {
	l := Link{Hub: netip.MustParseAddrPort("192.0.2.7:8080"), Key: Key{1, 2, 15: 9}}
	got, err := ParseLink(l.Marshal())
	if err != nil || got != l {
		t.Errorf("round trip: %+v %v", got, err)
	}
	for _, b := range [][]byte{nil, {0x0c}, l.Marshal()[1:], append(l.Marshal(), 0)} {
		if _, err := ParseLink(b); err == nil {
			t.Errorf("%x accepted", b)
		}
	}
}
