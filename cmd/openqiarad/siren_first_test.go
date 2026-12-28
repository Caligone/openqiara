package main

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/caligone/openqiara/internal/alarm"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/mqtt"
	"github.com/caligone/openqiara/internal/publisher"
)

// silentBroker accepts an MQTT connection, then never answers anything.
func silentBroker(t *testing.T) (url string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte{0x20, 2, 0, 0}) // CONNACK, accepted
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return "tcp://" + l.Addr().String()
}

// alertSiren tells when it is asked to wail.
type alertSiren struct {
	noSiren
	alert chan struct{}
}

func (s alertSiren) Alert() { s.alert <- struct{}{} }

// TestSirenDoesNotWaitForBroker: Home Assistant connected but frozen, the
// siren wails at once, from the first sensor to the engine's own state.
func TestSirenDoesNotWaitForBroker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.DiscardHandler)
	no, yes := false, true
	keypad := camera.Sensor{ID: 14, Type: "KPD"}
	door := camera.Sensor{ID: 2, Type: "DWS", Open: &no}
	motion := camera.Sensor{ID: 3, Type: "PIR", Motion: &yes}

	mq := publisher.NewMQTTPublisher(mqtt.Config{Broker: silentBroker(t)}, log)
	start := time.Now()
	if err := mq.Start(ctx, []camera.Sensor{keypad, door, motion}, &publisher.CommandHandler{}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); !mq.IsConnected(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not connected")
		}
	}
	pubs := []publisher.Publisher{mq}

	siren := alertSiren{alert: make(chan struct{}, 1)}
	engine := alarm.New(filepath.Join(t.TempDir(), "alarm.json"), siren,
		func(int) alarm.SensorConfig { return alarm.SensorConfig{Instant: true} },
		func(s alarm.Snapshot) { _ = mq.PublishAlarmState(ctx, string(s.State)) }, log)
	defer engine.Close()
	engine.HandleCommand("arm_away", alarm.SourceRemote)

	cam := eventsOnly{events: make(chan camera.SensorEvent, 2)}
	cam.events <- camera.SensorEvent{SensorID: 2, Sensor: door}
	cam.events <- camera.SensorEvent{SensorID: 3, Sensor: motion}
	close(cam.events)
	store := config.NewStore(filepath.Join(t.TempDir(), "config.json"))
	forwardEvents(ctx, cam, pubs, nil, engine, store, nil, nil, log)

	<-siren.alert
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the siren wailed after %v: it waits for the broker", d)
	}
}
