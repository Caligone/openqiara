package publisher

import (
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

var loopback = net.IPv4(127, 0, 0, 1)

// TestRTPEndpoint: packets from iOS's address are stamped, from any port;
// a sender closing its conn leaves the port open for the next one.
func TestRTPEndpoint(t *testing.T) {
	ios, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ios.Close() }()
	var seen atomic.Int64
	ep, err := listenRTP(loopback, ios.LocalAddr().(*net.UDPAddr), &seen)
	if err != nil {
		t.Fatal(err)
	}
	defer ep.close()
	go ep.watch()

	// iOS's RTCP, from another port than the one we send to.
	other, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: loopback, Port: int(ep.port())})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if _, err := other.Write([]byte{0x80, 201}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the packet stamped", func() bool { return seen.Load() != 0 })

	for run := range 2 { // Start, then Reconfigure: same port
		conn := ep.sendConn()
		if _, err := conn.Write([]byte{byte(run)}); err != nil {
			t.Fatalf("run %d: write: %v", run, err)
		}
		buf := make([]byte, 8)
		_ = ios.SetReadDeadline(time.Now().Add(time.Second))
		n, from, err := ios.ReadFromUDP(buf)
		if err != nil || n != 1 || buf[0] != byte(run) || from.Port != int(ep.port()) {
			t.Fatalf("run %d: iOS got %v from %v, %v", run, buf[:n], from, err)
		}
		_ = conn.Close()
		if _, err := conn.Read(buf); err != io.EOF {
			t.Fatalf("run %d: read after close = %v, want EOF", run, err)
		}
	}
}

// TestWatchIdle: a session iOS stopped answering is closed; one whose iOS
// never sent a packet keeps streaming.
func TestWatchIdle(t *testing.T) {
	c := &HomeKitCamera{log: slog.New(slog.NewTextHandler(io.Discard, nil)), sessions: map[string]*cameraSession{}}
	newSession := func(id string, packet time.Time) *cameraSession {
		var seen atomic.Int64
		ep, err := listenRTP(loopback, &net.UDPAddr{IP: loopback, Port: 9}, &seen)
		if err != nil {
			t.Fatal(err)
		}
		sess := &cameraSession{id: []byte(id), video: ep, audio: ep, done: make(chan struct{}),
			lastCommand: time.Now().Add(-time.Hour)}
		if !packet.IsZero() {
			sess.lastPacket.Store(packet.UnixNano())
		}
		sess.run = &streamRun{cancel: func() {}, sender: &srtpVideoSender{}, audioSender: &srtpAudioSender{}}
		c.sessions[id] = sess
		go c.watchIdle(sess)
		return sess
	}
	gone := newSession("gone", time.Now().Add(-time.Minute))
	alive := newSession("alive", time.Now().Add(time.Hour))
	mute := newSession("mute", time.Time{})

	waitFor(t, "the silent session closed", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return gone.closed && gone.run == nil && c.sessions["gone"] == nil
	})
	time.Sleep(1500 * time.Millisecond) // a check or more past
	c.mu.Lock()
	aliveClosed, muteClosed := alive.closed, mute.closed
	c.mu.Unlock()
	if aliveClosed || muteClosed {
		t.Errorf("closed: alive %v, mute %v, want neither", aliveClosed, muteClosed)
	}
	c.closeSession(gone) // twice: nothing more
	c.closeSession(alive)
	c.closeSession(mute)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout waiting for %s", what)
}
