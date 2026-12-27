package main

import (
	"testing"
	"testing/fstest"
)

func TestProcessRunning(t *testing.T) {
	stat := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	other := stat("1 (init) S 0 1 1 0")
	for _, tc := range []struct {
		name string
		proc fstest.MapFS
		want bool
	}{
		{"running", fstest.MapFS{"1/stat": other, "1132/stat": stat("1132 (hlcamd) S 1 576 576 0")}, true},
		{"stuck in a call", fstest.MapFS{"1132/stat": stat("1132 (hlcamd) D 1 576 576 0")}, true},
		{"zombie", fstest.MapFS{"1/stat": other, "1132/stat": stat("1132 (hlcamd) Z 1 576 576 0")}, false},
		{"zombie, another runs", fstest.MapFS{"900/stat": stat("900 (hlcamd) Z 1 0"), "1132/stat": stat("1132 (hlcamd) R 1 0")}, true},
		{"gone", fstest.MapFS{"1/stat": other, "uptime": stat("12.3 4.5")}, false},
		{"another's name", fstest.MapFS{"7/stat": stat("7 (hlcamd (old)) S 1 0")}, false},
		{"cut short", fstest.MapFS{"7/stat": stat("7 (hlcamd)")}, false},
	} {
		if err := processRunning(tc.proc, "hlcamd"); (err == nil) != tc.want {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
