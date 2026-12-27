package main

import (
	"testing"
	"time"
)

func TestParseUptime(t *testing.T) {
	if d, err := parseUptime("4521.37 9000.12\n"); err != nil || d != 4521*time.Second {
		t.Errorf("%v %v", d, err)
	}
	for _, s := range []string{"", "x 1"} {
		if _, err := parseUptime(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
