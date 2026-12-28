package mqtt

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// waiting is a publisher whose messages wait to be sent by hand.
func waiting(topicsAndPayloads ...string) (*HAPublisher, *recordingClient) {
	p, c := newRecordingPublisher()
	p.synchronous = false
	publishAll(p, topicsAndPayloads...)
	return p, c
}

func publishAll(p *HAPublisher, topicsAndPayloads ...string) {
	for m := range slices.Chunk(topicsAndPayloads, 2) {
		_ = p.publish(context.Background(), m[0], []byte(m[1]))
	}
}

func (c *recordingClient) sent() (sent []string) {
	for _, m := range c.published {
		sent = append(sent, m.topic+"="+m.payload)
	}
	return sent
}

// Connected, a door opened then closed at once is told as such, however busy
// the broker is: Alarmo must go off.
func TestEveryChangeSentWhileConnected(t *testing.T) {
	p, c := waiting("door", "closed", "door", "open", "door", "closed")
	for p.sendNext() == nil {
	}
	if want := []string{"door=closed", "door=open", "door=closed"}; !slices.Equal(c.sent(), want) {
		t.Errorf("sent %q, want %q", c.sent(), want)
	}
}

// Changes that waited for a connection that is lost are not told late.
func TestOnlyLastStateAfterOutage(t *testing.T) {
	p, c := waiting("camera", "config", "door", "open", "door", "closed")
	c.closed = true
	if err := p.sendNext(); !errors.Is(err, errNotConnected) {
		t.Fatal(err)
	}
	publishAll(p, "door", "open", "door", "closed")
	c.closed = false
	p.resendAll()
	for p.sendNext() == nil {
	}
	if want := []string{"camera=config", "door=closed"}; !slices.Equal(c.sent(), want) {
		t.Errorf("sent %q, want %q", c.sent(), want)
	}
}

// A message the broker never acknowledges does not hold up the others, and
// is tried again unless a newer one of its topic follows.
func TestRefusedMessageDoesNotBlock(t *testing.T) {
	p, c := waiting("refused", "1", "door", "open", "refused", "2")
	c.refused = "refused"
	for range 4 {
		if err := p.sendNext(); err != nil && !errors.Is(err, ErrNoAnswer) {
			t.Fatal(err)
		}
	}
	if want := []string{"refused=1", "door=open", "refused=2", "refused=2"}; !slices.Equal(c.sent(), want) {
		t.Errorf("sent %q, want %q", c.sent(), want)
	}
}

// A broker that takes nothing does not fill the memory.
func TestPendingIsBounded(t *testing.T) {
	p, _ := waiting()
	for range 3 * maxPending {
		publishAll(p, "door", "open")
	}
	if n := len(p.out.pending); n > maxPending {
		t.Errorf("%d messages pending", n)
	}
}

// A removed topic is forgotten once the broker knows.
func TestRemovedTopicForgotten(t *testing.T) {
	p, c := waiting("door", "config", "door", "")
	for p.sendNext() == nil {
	}
	p.resendAll()
	if err := p.sendNext(); !errors.Is(err, errNothingToSend) || len(c.published) != 2 {
		t.Errorf("%v, sent %q", err, c.sent())
	}
}
