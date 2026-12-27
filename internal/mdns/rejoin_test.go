package mdns

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"testing"
)

type closer func()

func (c closer) Close() error { c(); return nil }

// TestKeeper: the group is joined once per interface, again once it is
// recreated (another index, #148), and tried again when joining failed.
func TestKeeper(t *testing.T) {
	var index int // 0: no interface
	var joinErr error
	var joined, left []int
	k := keeper{
		log: slog.New(slog.DiscardHandler),
		find: func() (*net.Interface, error) {
			if index == 0 {
				return nil, errors.New("no such interface")
			}
			return &net.Interface{Index: index, Name: "ssv0"}, nil
		},
		join: func(i *net.Interface) (io.Closer, error) {
			if joinErr != nil {
				return nil, joinErr
			}
			joined = append(joined, i.Index)
			return closer(func() { left = append(left, i.Index) }), nil
		},
	}
	expect := func(step string, wantJoined, wantLeft []int) {
		t.Helper()
		k.check()
		if !slices.Equal(joined, wantJoined) || !slices.Equal(left, wantLeft) {
			t.Fatalf("%s: joined %v, left %v; want %v, %v", step, joined, left, wantJoined, wantLeft)
		}
	}
	expect("no interface yet", nil, nil)
	index = 5
	expect("there", []int{5}, nil)
	expect("the same", []int{5}, nil)
	index = 0
	expect("gone", []int{5}, nil)
	index, joinErr = 9, errors.New("not ready")
	expect("back, joining fails", []int{5}, nil)
	joinErr = nil
	expect("tried again", []int{5, 9}, []int{5})
	k.leave()
	expect("left", []int{5, 9}, []int{5, 9})
}
