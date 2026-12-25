package publisher

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// rtpEndpoint is our end of one RTP stream (video or audio) of a live
// session: a UDP port we give iOS in SetupEndpoints, kept until the
// session closes, through Reconfigure. iOS sends its RTCP reports to it:
// any packet from iOS's address tells it is still watching.
type rtpEndpoint struct {
	udp    *net.UDPConn
	remote *net.UDPAddr
	seen   *atomic.Int64 // last packet from iOS, unix nanoseconds, shared by the session's endpoints
}

// listenRTP opens a UDP port on local, for a stream to remote.
func listenRTP(local net.IP, remote *net.UDPAddr, seen *atomic.Int64) (*rtpEndpoint, error) {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local})
	if err != nil {
		return nil, err
	}
	return &rtpEndpoint{udp: udp, remote: remote, seen: seen}, nil
}

func (e *rtpEndpoint) port() uint16 { return uint16(e.udp.LocalAddr().(*net.UDPAddr).Port) }

// watch reads the port until it is closed, and stamps every packet from
// iOS. Any port: iOS need not send from the one we send to. What it sends
// is not read: its arrival is enough.
func (e *rtpEndpoint) watch() {
	buf := make([]byte, 1500)
	for {
		_, from, err := e.udp.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if from.IP.Equal(e.remote.IP) {
			e.seen.Store(time.Now().UnixNano())
		}
	}
}

func (e *rtpEndpoint) close() { _ = e.udp.Close() }

// sendConn is the net.Conn a sender's SRTP session writes to iOS through.
// Its reads wait for Close, since watch reads the port. Closing it, as
// the SRTP session does when the sender stops, leaves the port open for
// the next sender.
func (e *rtpEndpoint) sendConn() net.Conn {
	return &sendConn{e: e, done: make(chan struct{})}
}

type sendConn struct {
	e    *rtpEndpoint
	done chan struct{}
	once sync.Once
}

func (c *sendConn) Write(b []byte) (int, error) { return c.e.udp.WriteToUDP(b, c.e.remote) }

// Read returns io.EOF once closed: the SRTP session then stops reading
// without logging an error.
func (c *sendConn) Read([]byte) (int, error) {
	<-c.done
	return 0, io.EOF
}

func (c *sendConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func (c *sendConn) LocalAddr() net.Addr                { return c.e.udp.LocalAddr() }
func (c *sendConn) RemoteAddr() net.Addr               { return c.e.remote }
func (c *sendConn) SetDeadline(t time.Time) error      { return nil }
func (c *sendConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *sendConn) SetWriteDeadline(t time.Time) error { return nil }
