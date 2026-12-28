package rtspserver

import (
	"log/slog"
	"net"
	"testing"
)

// TestHomeOnlyByDefault: unless told otherwise, the listener is the one that
// sorts the addresses (internal/homenet), not a plain one.
func TestHomeOnlyByDefault(t *testing.T) {
	for _, anyAddress := range []bool{false, true} {
		ln, err := New(Config{AnyAddress: anyAddress}, nil, slog.New(slog.DiscardHandler)).listenFunc()("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if _, plain := ln.(*net.TCPListener); plain != anyAddress {
			t.Errorf("any address %v: listener %T", anyAddress, ln)
		}
		_ = ln.Close()
	}
}
