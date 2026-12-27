package main

import "testing"

func TestShutterOrder(t *testing.T) {
	for _, tc := range []struct {
		data     string
		open, ok bool
	}{
		{"\x06\x01", true, true},
		{"\x06\x00", false, true},
		{"\x0c", false, false},
		{"\x06", false, false},
	} {
		if open, ok := shutterOrder([]byte(tc.data)); open != tc.open || ok != tc.ok {
			t.Errorf("%x: %v %v", tc.data, open, ok)
		}
	}
}
