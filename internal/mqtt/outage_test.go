package mqtt

import (
	"context"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/caligone/openqiara/internal/camera"
)

// testBroker is the little of an MQTT broker the real client needs to go
// through an outage: it acknowledges, records what it gets, and can stop,
// come back, or stay connected without answering.
type testBroker struct {
	t    *testing.T
	addr string

	mu           sync.Mutex
	listener     net.Listener
	conns        []net.Conn
	silent       bool
	cleanSession bool // as asked by the last client
	got          []recordedPublish
}

func startBroker(t *testing.T) *testBroker {
	b := &testBroker{t: t, addr: "127.0.0.1:0"}
	b.start()
	t.Cleanup(b.stop)
	return b
}

func (b *testBroker) start() {
	b.t.Helper()
	l, err := net.Listen("tcp", b.addr)
	if err != nil {
		b.t.Fatal(err)
	}
	b.mu.Lock()
	b.listener, b.addr, b.silent = l, l.Addr().String(), false
	b.mu.Unlock()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.conns = append(b.conns, c)
			b.mu.Unlock()
			go b.serve(c)
		}
	}()
}

func (b *testBroker) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.listener.Close()
	for _, c := range b.conns {
		_ = c.Close()
	}
	b.conns = nil
}

func (b *testBroker) serve(c net.Conn) {
	for {
		p, err := packets.ReadPacket(c)
		if err != nil {
			return
		}
		b.answer(c, p)
	}
}

func (b *testBroker) answer(c net.Conn, p packets.ControlPacket) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.silent {
		return
	}
	switch p := p.(type) {
	case *packets.ConnectPacket:
		b.cleanSession = p.CleanSession
		_ = packets.NewControlPacket(packets.Connack).Write(c)
	case *packets.PublishPacket:
		b.got = append(b.got, recordedPublish{topic: p.TopicName, retain: p.Retain, payload: string(p.Payload)})
		ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
		ack.MessageID = p.MessageID
		_ = ack.Write(c)
	case *packets.PingreqPacket:
		_ = packets.NewControlPacket(packets.Pingresp).Write(c)
	}
}

func (b *testBroker) setSilent() { b.mu.Lock(); b.silent = true; b.mu.Unlock() }

// on lists the payloads received on a topic, in order.
func (b *testBroker) on(topic string) (payloads []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.got {
		if m.topic == topic {
			payloads = append(payloads, m.payload)
		}
	}
	return payloads
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

// connect starts a publisher on the broker, reachable or not.
func connect(t *testing.T, b *testBroker, sensors ...camera.Sensor) *HAPublisher {
	t.Helper()
	p := NewHAPublisher(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); p.client.Disconnect(0) })
	if err := p.Connect(ctx, Config{Broker: "tcp://" + b.addr}, sensors); err != nil {
		t.Fatal(err)
	}
	return p
}

// connected is a publisher whose first connection is over.
func connected(t *testing.T) (*testBroker, *HAPublisher) {
	t.Helper()
	b := startBroker(t)
	p := connect(t, b)
	shutter, _ := ShutterDiscoveryPayload("openqiara")
	waitFor(t, "discovery", func() bool { return len(b.on(shutter)) > 0 })
	return b, p
}

const orderTopic = "alarmo/command"

// comeBack restarts the broker, then leaves the client the time to send what
// it would send again.
func comeBack(t *testing.T, b *testBroker, p *HAPublisher) {
	t.Helper()
	b.start()
	waitFor(t, "reconnection", p.IsConnected)
	time.Sleep(time.Second)
}

// An order given while the broker is away fails at once, and is not carried
// out when it comes back: the house may be in another state by then.
func TestOrderDuringOutageIsNeverSent(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })

	start := time.Now()
	if err := p.PublishCommand(context.Background(), orderTopic, []byte("DISARM")); err == nil {
		t.Error("order given without a broker told as sent")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("order without a broker held its caller for %v", d)
	}

	comeBack(t, b, p)
	if got := b.on(orderTopic); len(got) != 0 {
		t.Errorf("order sent late: %q", got)
	}
}

// Same for an order sent on a connection that no longer answers.
func TestUnansweredOrderIsNotSentAgain(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	b.setSilent()
	if err := p.PublishCommand(context.Background(), orderTopic, []byte("ARM_AWAY")); err == nil {
		t.Error("order without an answer told as sent")
	}
	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	comeBack(t, b, p)
	if got := b.on(orderTopic); len(got) != 0 {
		t.Errorf("order sent late: %q", got)
	}
}

// The broker must not keep the orders of Home Assistant either while the
// camera is away: that is what a clean session asks.
func TestSessionIsClean(t *testing.T) {
	t.Parallel()
	b, _ := connected(t)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.cleanSession {
		t.Error("the broker is asked to keep the orders given during an absence")
	}
}

// States told during an outage reach the broker when it is back: the last
// one of each topic, once.
func TestLastStateSentAfterOutage(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	for _, state := range []string{"arming", "armed_away", "triggered", "disarmed"} {
		_ = p.PublishAlarmState(context.Background(), 0, state)
	}
	comeBack(t, b, p)
	if got := b.on("openqiara/alarm/state"); !slices.Equal(got, []string{"disarmed"}) {
		t.Errorf("states after the outage = %q, want the last one only", got)
	}
}

// Everything the broker must hold is sent on each connection, as changed
// during the outage: a sensor removed meanwhile does not come back.
func TestOutageChangesAreKept(t *testing.T) {
	t.Parallel()
	b := startBroker(t)
	b.stop() // unreachable at boot
	door, motion := camera.Sensor{ID: 2, Type: "DWS"}, camera.Sensor{ID: 3, Type: "PIR"}
	p := connect(t, b, door, motion)
	ctx := context.Background()
	_ = p.PublishAlarmDiscovery(ctx, camera.Sensor{ID: 14, Type: "KPD"})
	_ = p.PublishIVDiscovery(ctx)
	_ = p.RemoveDiscovery(ctx, motion.ID)
	door.Label = "Porte"
	_ = p.PublishDiscovery(ctx, door)

	for range 2 { // the first connection, then a broker that restarted empty
		b.mu.Lock()
		b.got = nil
		b.mu.Unlock()
		comeBack(t, b, p)
		human, _ := IVDetectionDiscoveryPayload("openqiara", "human")
		pet, _ := IVDetectionDiscoveryPayload("openqiara", "pet")
		for _, topic := range []string{"openqiara/status", alarmTopic(14), human, pet} {
			if len(b.on(topic)) != 1 {
				t.Errorf("%s sent %d times, want once", topic, len(b.on(topic)))
			}
		}
		if got := b.on("homeassistant/binary_sensor/openqiara_2/config"); len(got) != 1 || !strings.Contains(got[0], "Porte") {
			t.Errorf("renamed door: %q", got)
		}
		for _, payload := range b.on("homeassistant/binary_sensor/openqiara_3/config") {
			if payload != "" {
				t.Errorf("removed sensor back: %q", payload)
			}
		}
		b.stop()
		waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	}
}

// Publishing never waits for the broker, whatever it does, and an order does
// not wait behind what is being published.
func TestPublishingNeverWaits(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	b.setSilent()
	start := time.Now()
	for i := range 1000 {
		_ = p.PublishState(context.Background(), camera.Sensor{ID: i % 5, Type: "DWS", Open: new(i%2 == 0)})
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("publishing with a silent broker took %v", d)
	}
	b.stop()
	waitFor(t, "disconnection", func() bool { return !p.IsConnected() })
	start = time.Now()
	if err := p.PublishCommand(context.Background(), orderTopic, []byte("DISARM")); err == nil {
		t.Error("order given without a broker told as sent")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("order without a broker held its caller for %v", d)
	}
}

// What was published just before a stop still goes out, before "offline".
func TestCloseSendsTheRest(t *testing.T) {
	t.Parallel()
	b, p := connected(t)
	for _, state := range []string{"triggered", "disarmed"} {
		_ = p.PublishAlarmState(context.Background(), 0, state)
	}
	_ = p.Close()
	if got := b.on("openqiara/alarm/state"); !slices.Equal(got, []string{"triggered", "disarmed"}) {
		t.Errorf("states before the stop: %q", got)
	}
	if got := b.on("openqiara/status"); len(got) == 0 || got[len(got)-1] != statusOffline {
		t.Errorf("status: %q", got)
	}
}

// fakeMessage is a message as the broker gives it.
type fakeMessage struct {
	topic, payload string
	retained       bool
}

func (m fakeMessage) Duplicate() bool   { return false }
func (m fakeMessage) Qos() byte         { return qos }
func (m fakeMessage) Retained() bool    { return m.retained }
func (m fakeMessage) Topic() string     { return m.topic }
func (m fakeMessage) MessageID() uint16 { return 0 }
func (m fakeMessage) Payload() []byte   { return []byte(m.payload) }
func (m fakeMessage) Ack()              {}

// A retained order comes back on every connection: it is not carried out.
// The retained state of Alarmo is what the camera starts from: kept.
func TestRetainedOrdersIgnored(t *testing.T) {
	p, _ := newRecordingPublisher()
	p.prefix = "openqiara"
	var done []string
	do := func(what string) { done = append(done, what) }
	p.SetupAlarmCommandHandler(0, func(string) { do("alarm") }, p.log)
	p.SetupSirenCommandHandler([]camera.Sensor{{ID: 14, Type: "SRN"}}, func(int, string) { do("siren") }, p.log)
	p.SetupShutterCommandHandler(func(bool) { do("shutter") }, p.log)
	p.SetupSatelliteShutterHandler(func(int, bool) { do("satellite") })
	p.Subscribe("alarmo/state", func(string, []byte) { do("alarmo") })

	give := func(retained bool) []string {
		done = nil
		for _, m := range []struct{ filter, topic, payload string }{
			{"openqiara/alarm/set", "openqiara/alarm/set", "DISARM"},
			{"openqiara/siren/14/set", "openqiara/siren/14/set", "ON"},
			{"openqiara/shutter/set", "openqiara/shutter/set", "open"},
			{"openqiara/camera/+/shutter/set", "openqiara/camera/30/shutter/set", "open"},
			{"alarmo/state", "alarmo/state", "armed_away"},
		} {
			p.subs[m.filter].handler(p.client, fakeMessage{m.topic, m.payload, retained})
		}
		return done
	}
	if got, want := give(false), []string{"alarm", "siren", "shutter", "satellite", "alarmo"}; !slices.Equal(got, want) {
		t.Errorf("fresh messages: %v, want %v", got, want)
	}
	if got, want := give(true), []string{"alarmo"}; !slices.Equal(got, want) {
		t.Errorf("retained messages: %v, want %v", got, want)
	}
}
