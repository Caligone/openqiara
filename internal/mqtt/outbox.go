package mqtt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
)

var (
	errNotConnected = errors.New("mqtt client not connected")
	// ErrNoAnswer: the message left, and the broker said nothing. It may have
	// it, or get it yet if the network comes back before the outage is noticed.
	ErrNoAnswer = errors.New("the mqtt broker does not answer")
)

const (
	retryDelay = time.Second // between the tries of a message that failed
	// maxPending bounds what waits for a broker that is connected but takes
	// nothing: past it, only the last message of each topic is kept.
	maxPending = 500
	closeDelay = time.Second // what Close leaves to send the rest
)

// outbox is what the broker must hold: the last message of each retained
// topic, states and discovery configs. Publishing notes the message here and
// never waits: neither the alarm nor the siren may depend on the broker. One
// goroutine sends (runOutbox).
//
// While connected, every message goes out, in order: Alarmo must see a door
// opened then closed at once. During an outage only the last one of each
// topic is kept: back online, Home Assistant is told where things stand, and
// Alarmo does not go off for a door opened an hour ago. Each connection sends
// it all again: the broker may have missed some of it, or restarted empty.
type outbox struct {
	last    map[string]*outMessage
	topics  []string // of last, in the order of their first message: the camera's device before its sensors
	pending []*outMessage
	missedReport
}

type outMessage struct {
	topic   string
	payload []byte
	episode *episode // what it tells that must not go unnoticed, nil for nothing
}

func (o *outbox) note(m *outMessage, connected bool) {
	topic := m.topic
	if before := o.last[topic]; before != nil && m.episode != nil && before.episode != nil && before.episode.what == m.episode.what {
		m.episode = before.episode // still going on
	}
	if o.last == nil {
		o.last = map[string]*outMessage{}
	}
	if o.last[topic] == nil {
		o.topics = append(o.topics, topic)
	}
	o.last[topic] = m
	o.pending = append(o.pending, m)
	if !connected || len(o.pending) > maxPending {
		o.keepLast(topic)
	}
}

// keepLast skips the pending messages of topic that another one follows.
func (o *outbox) keepLast(topic string) {
	var before *outMessage
	for _, m := range slices.Clone(o.pending) {
		if m.topic != topic {
			continue
		}
		if before != nil {
			o.skip(before, m)
		}
		before = m
	}
}

// skip gives m up for next, the one that follows it on its topic. What m told
// is missed, unless next tells it too or the broker heard of it before.
func (o *outbox) skip(m, next *outMessage) {
	o.drop(m)
	if e := m.episode; e != nil && e != next.episode && !e.told {
		e.told = true
		o.missed.add(m.topic, e.what, e.at)
	}
}

func (o *outbox) drop(m *outMessage) {
	o.pending = slices.DeleteFunc(o.pending, func(p *outMessage) bool { return p == m })
}

// sent tells that the broker has m. An empty message removes its topic from
// the broker: nothing left to hold.
func (o *outbox) sent(m *outMessage) {
	o.drop(m)
	if m.episode != nil {
		m.episode.told = true
	}
	if m == o.report {
		o.report, o.reported = nil, nil
	}
	if len(m.payload) == 0 && o.last[m.topic] == m {
		delete(o.last, m.topic)
		o.topics = slices.DeleteFunc(o.topics, func(t string) bool { return t == m.topic })
	}
}

// failed puts m behind the others, which may go through (a broker may refuse
// a topic without a word), unless a newer one of its topic follows.
func (o *outbox) failed(m *outMessage) {
	o.drop(m)
	if o.last[m.topic] == m {
		o.pending = append(o.pending, m)
		return
	}
	for _, next := range o.pending {
		if next.topic == m.topic {
			o.skip(m, next)
			return
		}
	}
}

func (o *outbox) resendAll() {
	for _, topic := range o.topics {
		o.keepLast(topic)
	}
	o.pending = nil
	for _, topic := range o.topics {
		o.pending = append(o.pending, o.last[topic])
	}
}

// publish has the broker hold payload on topic, now or as soon as it can be
// reached. It never waits, and so has no failure to tell: runOutbox logs
// them.
func (p *HAPublisher) publish(ctx context.Context, topic string, payload []byte) error {
	return p.publishHappening(ctx, topic, payload, "")
}

// publishHappening publishes a state that tells of something: reported if the
// state is skipped.
func (p *HAPublisher) publishHappening(_ context.Context, topic string, payload []byte, happening string) error {
	m := &outMessage{topic: topic, payload: payload}
	if happening != "" {
		m.episode = &episode{what: happening, at: time.Now()}
	}
	p.outMu.Lock()
	p.out.note(m, p.client != nil && p.client.IsConnectionOpen())
	p.outMu.Unlock()
	if p.synchronous {
		for p.sendNext() == nil {
		}
		return nil
	}
	p.wakeOutbox()
	return nil
}

func (p *HAPublisher) wakeOutbox() {
	select {
	case p.wake <- struct{}{}:
	default: // awake already
	}
}

// resendAll sends the whole outbox again, on a new connection.
func (p *HAPublisher) resendAll() {
	p.outMu.Lock()
	p.out.resendAll()
	p.outMu.Unlock()
	p.wakeOutbox()
}

// runOutbox sends what is pending, while the connection is open.
func (p *HAPublisher) runOutbox(ctx context.Context) {
	for {
		err := p.sendNext()
		if err == nil {
			p.reportMissed() // the broker is back
			continue
		}
		var retry <-chan time.Time
		if !errors.Is(err, errNothingToSend) && !errors.Is(err, errNotConnected) {
			p.log.Warn("mqtt: not sent, trying again", "error", err)
			retry = time.After(retryDelay)
		}
		select {
		case <-ctx.Done():
			return
		case <-p.wake: // something new, or a new connection
		case <-retry:
		}
	}
}

var errNothingToSend = errors.New("nothing to send")

// sendNext sends the first pending message and waits for the broker to
// acknowledge it.
func (p *HAPublisher) sendNext() error {
	p.outMu.Lock()
	if len(p.out.pending) == 0 {
		p.outMu.Unlock()
		return errNothingToSend
	}
	m := p.out.pending[0]
	p.outMu.Unlock()

	err := p.send(m.topic, m.payload, retained)
	p.outMu.Lock()
	defer p.outMu.Unlock()
	if err == nil {
		p.out.sent(m)
	} else if !errors.Is(err, errNotConnected) {
		p.out.failed(m)
	}
	return err
}

// settle leaves the outbox closeDelay at most to empty, before a stop.
func (p *HAPublisher) settle() {
	for end := time.Now().Add(closeDelay); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		p.outMu.Lock()
		left := len(p.out.pending)
		p.outMu.Unlock()
		if left == 0 || !p.client.IsConnectionOpen() {
			return
		}
	}
}

// send sends one message on the open connection and waits for the broker to
// acknowledge it, publishTimeout at most.
func (p *HAPublisher) send(topic string, payload []byte, retain bool) error {
	if p.client == nil || !p.client.IsConnectionOpen() {
		return errNotConnected
	}
	token := p.client.Publish(topic, qos, retain, payload)
	if !token.WaitTimeout(publishTimeout) {
		return fmt.Errorf("mqtt publish on %s: %w", topic, ErrNoAnswer)
	}
	if err := token.Error(); err != nil {
		return fmt.Errorf("mqtt publish %s: %w", topic, err)
	}
	p.log.Info("mqtt published", "topic", topic, "size", len(payload))
	return nil
}

// noStore keeps paho from sending again, on the next connection, what got no
// acknowledgment on this one: it would do so with the orders too, in no
// order. The outbox takes care of the rest.
type noStore struct{}

func (noStore) Open()                             {}
func (noStore) Close()                            {}
func (noStore) Reset()                            {}
func (noStore) Put(string, packets.ControlPacket) {}
func (noStore) Get(string) packets.ControlPacket  { return nil }
func (noStore) All() []string                     { return nil }
func (noStore) Del(string)                        {}
