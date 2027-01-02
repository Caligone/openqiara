package main

import (
	"testing"
	"testing/fstest"
)

func TestProcessRunning(t *testing.T) {
	type process struct{ stat, cmdline string }
	const hlcamd = "/media/hlcamd/hlcamd\x00-d\x0075\x00"
	other := process{"1 (init) S 0 1 1 0", "init\x00"}
	for _, tc := range []struct {
		name string
		proc map[string]process
		want bool
	}{
		{"running", map[string]process{"1": other, "1132": {"1132 (hlcamd) S 1 576 576 0", hlcamd}}, true},
		{"stuck in a call", map[string]process{"1132": {"1132 (hlcamd) D 1 576 576 0", hlcamd}}, true},
		{"zombie", map[string]process{"1": other, "1132": {"1132 (hlcamd) Z 1 576 576 0", ""}}, false},
		// 2027-01-02: the driver faulted as hlcamd exited, no video for 33 min.
		{"stuck as it exits", map[string]process{"1": other, "1105": {"1105 (hlcamd) D 1 576 576 0", ""}}, false},
		{"zombie, another runs", map[string]process{"900": {"900 (hlcamd) Z 1 0", ""}, "1132": {"1132 (hlcamd) R 1 0", hlcamd}}, true},
		{"gone", map[string]process{"1": other}, false},
		{"another's name", map[string]process{"7": {"7 (hlcamd (old)) S 1 0", hlcamd}}, false},
	} {
		proc := fstest.MapFS{"uptime": {Data: []byte("12.3 4.5")}}
		for pid, p := range tc.proc {
			proc[pid+"/stat"] = &fstest.MapFile{Data: []byte(p.stat)}
			proc[pid+"/cmdline"] = &fstest.MapFile{Data: []byte(p.cmdline)}
		}
		if err := processRunning(proc, "hlcamd"); (err == nil) != tc.want {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
