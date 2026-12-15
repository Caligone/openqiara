package main

import (
	"encoding/binary"
	"testing"
)

func TestParseDescriptor(t *testing.T) {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b[12:], 40) // vendor
	binary.LittleEndian.PutUint32(b[16:], 48) // product
	binary.LittleEndian.PutUint32(b[28:], busSD)
	copy(b[40:], "Generic\x00")
	copy(b[48:], "SD Card  \x00")
	d, err := parseDescriptor(b)
	if err != nil || d.bus != busSD || d.name != "Generic SD Card" {
		t.Fatalf("got %+v, %v", d, err)
	}
	// No vendor nor product: a name all the same.
	binary.LittleEndian.PutUint32(b[12:], 0)
	binary.LittleEndian.PutUint32(b[16:], 0)
	if d, _ := parseDescriptor(b); d.name != "Carte SD" {
		t.Fatalf("got %q", d.name)
	}
	if _, err := parseDescriptor(b[:20]); err == nil {
		t.Fatal("a short descriptor parsed")
	}
}
