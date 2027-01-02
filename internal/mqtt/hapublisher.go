package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/caligone/openqiara/internal/camera"
)

const (
	qos            byte = 1
	retained            = true
	notRetained         = false
	connectTimeout      = 10 * time.Second
	publishTimeout      = 5 * time.Second

	keepAlive            = 30 * time.Second
	reconnectInterval    = 10 * time.Second
	maxReconnectInterval = 30 * time.Second

	// watchdogInterval is how often the watchdog checks the live connection.
	// watchdogGrace is how long the client may stay disconnected before the
	// watchdog forces a full Disconnect+Connect cycle — a belt-and-braces
	// escape hatch for paho states that never fire ConnectionLostHandler.
	watchdogInterval = 30 * time.Second
	watchdogGrace    = 90 * time.Second

	// <prefix>/status holds online from each connection, and offline by the
	// broker's last will when the camera drops off the network (Wi-Fi lost,
	// power cut) or by Close on a clean stop.
	statusOnline  = "online"
	statusOffline = "offline"
)

// statusTopic is where the camera says whether it is on the broker.
func statusTopic(prefix string) string { return prefix + "/status" }

// sensorAvailability makes a sensor's entities follow its radio link, read
// from the state it already publishes: unavailable once the sensor has been
// silent past its limit. Alarmo ignores an unavailable sensor unless told
// to trigger on it ("Trigger when unavailable", off by default).
func sensorAvailability(prefix string, sensorID int) []availabilityItem {
	return []availabilityItem{{
		Topic:               stateTopic(prefix, sensorID),
		PayloadAvailable:    statusOnline,
		PayloadNotAvailable: statusOffline,
		ValueTemplate:       "{{ '" + statusOnline + "' if value_json.reachable else '" + statusOffline + "' }}",
	}}
}

// cameraAvailability makes an entity follow the camera's status topic.
func cameraAvailability(prefix string) []availabilityItem {
	return []availabilityItem{{Topic: statusTopic(prefix), PayloadAvailable: statusOnline, PayloadNotAvailable: statusOffline}}
}

// HAPublisher implements Publisher for Home Assistant MQTT auto-discovery.
type HAPublisher struct {
	mu     sync.Mutex
	client mqtt.Client
	prefix string // topic prefix, default "openqiara"
	log    *slog.Logger
	cfg    Config // remembered so the watchdog can rebuild the client

	// satellites are the satellite cameras whose entities were created since
	// the start.
	satellites map[int]bool

	mainRead mainState // as last published

	// onConnect is invoked after discovery is (re)published on every successful
	// connection, letting the caller refresh live state (sensor/alarm). May be nil.
	onConnect func()

	// tempEntities: sensors whose temperature entity exists, made with their
	// first reading (see PublishState).
	tempEntities map[int]bool

	watchdogOnce sync.Once
	disconnected time.Time // zero when connected; set on first observed disconnect

	// subs are re-sent on every connection. Own lock: OnConnectHandler reads
	// them while Connect may still hold mu.
	subsMu sync.Mutex
	subs   map[string]subscription

	// Own lock, never held while waiting for the broker.
	outMu       sync.Mutex
	out         outbox
	wake        chan struct{} // for runOutbox
	synchronous bool          // tests only: publish sends at once
}

type subscription struct {
	qos     byte
	handler mqtt.MessageHandler
}

// SetOnConnect registers a callback invoked after discovery is (re)published on
// each successful broker connection. Used to re-push live sensor/alarm state.
func (p *HAPublisher) SetOnConnect(fn func()) {
	p.mu.Lock()
	p.onConnect = fn
	p.mu.Unlock()
}

// NewHAPublisher creates a new HAPublisher.
// If logger is nil, slog.Default() is used.
func NewHAPublisher(logger *slog.Logger) *HAPublisher {
	if logger == nil {
		logger = slog.Default()
	}
	return &HAPublisher{log: logger, wake: make(chan struct{}, 1)}
}

// Connect establishes the MQTT connection and publishes initial discovery configs.
func (p *HAPublisher) Connect(ctx context.Context, cfg Config, sensors []camera.Sensor) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	prefix := cfg.TopicPrefix
	if prefix == "" {
		prefix = "openqiara"
	}
	p.prefix = prefix
	p.cfg = cfg

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.Broker).
		SetClientID(clientID()).
		SetWill(statusTopic(prefix), statusOffline, qos, retained).
		// Nothing is kept from one connection to the next, by the broker or
		// by paho: an order given during an outage must not be carried out
		// minutes later. resubscribe and the outbox bring back the rest.
		SetCleanSession(true).
		SetStore(noStore{}).
		SetAutoReconnect(true).
		// ConnectRetry rearms reconnection even when the very first Connect()
		// fails (broker down at boot after a power cut). Without it, paho gives
		// up permanently on initial failure.
		SetConnectRetry(true).
		SetConnectRetryInterval(reconnectInterval).
		// Bound the reconnect backoff — paho's default max is 10 min, far too
		// long for a home alarm to stay silent after a broker blip.
		SetMaxReconnectInterval(maxReconnectInterval).
		// KeepAlive forces regular PINGREQ so a socket that dies silently
		// (broker reboot, NAT drop) is detected and reconnection kicks in.
		// The camera has no RTC: a boot-time clock jump can otherwise leave
		// paho's keepalive goroutine wedged with no lost-connection callback.
		SetKeepAlive(keepAlive).
		SetConnectTimeout(connectTimeout).
		SetWriteTimeout(publishTimeout).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			p.log.Warn("mqtt connection lost", "error", err)
		}).
		// Everything is sent on every connection — including the very first
		// one even if the broker was down at boot, and on each reconnect.
		// Retained + idempotent, so HA always recovers without a daemon restart.
		// The orders first: nothing keeps those given before that.
		SetOnConnectHandler(func(_ mqtt.Client) {
			p.log.Info("mqtt connected", "broker", cfg.Broker)
			p.resubscribe()
			p.resendAll()
			p.mu.Lock()
			fn := p.onConnect
			p.mu.Unlock()
			if fn != nil {
				go fn()
			}
		})

	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
		opts.SetPassword(cfg.Password)
	}

	// TLS: applied by paho only when the broker scheme is ssl://. A cert error
	// fails Connect instead of silently downgrading to plaintext.
	tlsCfg, err := buildTLSConfig(cfg)
	if err != nil {
		return fmt.Errorf("mqtt tls config: %w", err)
	}
	if tlsCfg != nil {
		opts.SetTLSConfig(tlsCfg)
	}

	p.client = mqtt.NewClient(opts)
	p.publishAllDiscovery(ctx, sensors)
	// In the background: the alarm starts after this, and must not wait for a
	// broker unreachable at boot. paho goes on trying by itself.
	token := p.client.Connect()
	go func() {
		if !token.WaitTimeout(connectTimeout) {
			p.log.Warn("mqtt connect timeout, will retry in background", "broker", cfg.Broker)
		} else if err := token.Error(); err != nil {
			p.log.Warn("mqtt connect failed, will retry in background", "broker", cfg.Broker, "error", err)
		}
	}()

	p.watchdogOnce.Do(func() {
		go p.watchdog(ctx)
		go p.runOutbox(ctx)
	})

	return nil
}

// watchdog is a last-resort recovery loop. paho's SetAutoReconnect handles the
// common cases, but on this RTC-less camera a boot-time clock jump can wedge
// paho with no ConnectionLostHandler firing and IsConnected() stuck false. If
// the client stays disconnected beyond watchdogGrace, we force a full teardown
// and reconnect. Runs until ctx is cancelled.
func (p *HAPublisher) watchdog(ctx context.Context) {
	ticker := time.NewTicker(watchdogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.mu.Lock()
			connected := p.client != nil && p.client.IsConnected()
			if connected {
				p.disconnected = time.Time{}
				p.mu.Unlock()
				continue
			}
			if p.disconnected.IsZero() {
				p.disconnected = time.Now()
				p.mu.Unlock()
				continue
			}
			if time.Since(p.disconnected) < watchdogGrace {
				p.mu.Unlock()
				continue
			}
			client := p.client
			p.disconnected = time.Now() // reset grace so we don't hammer
			p.mu.Unlock()

			p.log.Warn("mqtt watchdog: disconnected past grace, forcing reconnect",
				"grace", watchdogGrace)
			if client != nil {
				client.Disconnect(250)
				token := client.Connect()
				if token.WaitTimeout(connectTimeout) && token.Error() == nil {
					p.log.Info("mqtt watchdog: reconnect ok")
				} else {
					p.log.Warn("mqtt watchdog: reconnect failed, will retry")
				}
			}
		}
	}
}

// publishAllDiscovery publishes the discovery configs known at the start
// (caller must hold mu). The outbox sends them on each connection, as changed
// since: a sensor renamed or removed stays so.
func (p *HAPublisher) publishAllDiscovery(ctx context.Context, sensors []camera.Sensor) {
	if err := p.publish(ctx, statusTopic(p.prefix), []byte(statusOnline)); err != nil {
		p.log.Warn("status publish failed", "error", err)
	}
	// The camera first: the sensors point at its device (via_device).
	shutterTopic, shutterPayload := ShutterDiscoveryPayload(p.prefix)
	if err := p.publish(ctx, shutterTopic, shutterPayload); err != nil {
		p.log.Warn("shutter discovery failed", "error", err)
	}

	for _, discovery := range []func(string) (string, discoveryPayload){missedDiscovery, updateDiscovery} {
		topic, d := discovery(p.prefix)
		if payload, err := json.Marshal(d); err == nil {
			_ = p.publish(ctx, topic, payload)
		}
	}

	for _, s := range sensors {
		if err := p.publishDiscovery(ctx, s); err != nil {
			p.log.Warn("discovery publish failed", "sensor_id", s.ID, "error", err)
		}
		if s.Temperature != nil {
			p.setTempEntity(s.ID) // created here: the first reading must not create it again
		}
		for _, extra := range buildExtraDiscoveryTopics(p.prefix, s) {
			payload, err := json.Marshal(extra.Payload)
			if err != nil {
				continue
			}
			if err := p.publish(ctx, extra.Topic, payload); err != nil {
				p.log.Warn("extra discovery publish failed", "topic", extra.Topic, "error", err)
			}
		}
	}
}

// PublishShutterState publishes the shutter state to MQTT.
func (p *HAPublisher) PublishShutterState(ctx context.Context, open bool) error {
	payload, _ := json.Marshal(map[string]string{"state": shutterState(open)})
	return p.publish(ctx, p.prefix+"/shutter/state", payload)
}

func shutterState(open bool) string {
	if open {
		return "open"
	}
	return "closed"
}

// PublishIVDiscovery publishes the auto-discovery config for the two IV
// binary_sensors (human + pet). Idempotent ; à appeler une fois au boot.
func (p *HAPublisher) PublishIVDiscovery(ctx context.Context) error {
	for _, kind := range []string{"human", "pet"} {
		topic, payload := IVDetectionDiscoveryPayload(p.prefix, kind)
		if err := p.publish(ctx, topic, payload); err != nil {
			return err
		}
	}
	return nil
}

// PublishIVDetection met à jour l'état d'un binary_sensor IV
// (kind = "human" ou "pet"). detected = présence courante, confidence
// 0..1, ivObjectID = ID interne IV pour traçabilité.
func (p *HAPublisher) PublishIVDetection(ctx context.Context, kind string, detected bool, confidence float64, ivObjectID string) error {
	payload, _ := json.Marshal(map[string]any{
		"detected":   detected,
		"confidence": confidence,
		"object_id":  ivObjectID,
	})
	seen := camera.Sensor{Type: "CAM", Label: "Caméra"}
	if kind == "human" {
		seen.Human = &detected
	} else {
		seen.Pet = &detected
	}
	return p.publishHappening(ctx, p.prefix+"/iv/"+kind+"/state", payload, happening(seen))
}

// Subscribe subscribes to a raw MQTT topic with the given handler.
// Used for custom integrations like listening to alarmo/state.
func (p *HAPublisher) Subscribe(topic string, handler func(topic string, payload []byte)) {
	p.subscribe(topic, 0, func(_ mqtt.Client, msg mqtt.Message) {
		handler(msg.Topic(), msg.Payload())
	})
}

// subscribe registers a subscription, re-sent on every (re)connection, and
// sends it right away if the connection is open. paho never re-sends a
// SUBSCRIBE by itself (#59).
func (p *HAPublisher) subscribe(topic string, qos byte, handler mqtt.MessageHandler) {
	if p.client == nil {
		p.log.Warn("MQTT client nil, cannot subscribe", "topic", topic)
		return
	}
	p.subsMu.Lock()
	if p.subs == nil {
		p.subs = map[string]subscription{}
	}
	p.subs[topic] = subscription{qos: qos, handler: handler}
	p.subsMu.Unlock()

	if p.client.IsConnectionOpen() {
		p.sendSubscribe(topic, qos, handler)
	}
}

// resubscribe re-sends every registered subscription. Called from
// OnConnectHandler.
func (p *HAPublisher) resubscribe() {
	p.subsMu.Lock()
	subs := make(map[string]subscription, len(p.subs))
	for topic, s := range p.subs {
		subs[topic] = s
	}
	p.subsMu.Unlock()

	for topic, s := range subs {
		p.sendSubscribe(topic, s.qos, s.handler)
	}
}

func (p *HAPublisher) sendSubscribe(topic string, qos byte, handler mqtt.MessageHandler) {
	token := p.client.Subscribe(topic, qos, handler)
	go func() {
		if !token.WaitTimeout(publishTimeout) {
			p.log.Warn("mqtt subscribe timeout", "topic", topic)
			return
		}
		if err := token.Error(); err != nil {
			p.log.Warn("mqtt subscribe failed", "topic", topic, "error", err)
			return
		}
		p.log.Info("mqtt subscribed", "topic", topic)
	}()
}

// Unsubscribe removes a previous subscription.
func (p *HAPublisher) Unsubscribe(topic string) {
	p.subsMu.Lock()
	delete(p.subs, topic)
	p.subsMu.Unlock()
	if p.client == nil || !p.client.IsConnected() {
		return
	}
	p.client.Unsubscribe(topic)
}

// subscribeCommand subscribes to a topic of orders, leaving out the retained
// ones: the broker gives those again on every connection, however old.
func (p *HAPublisher) subscribeCommand(topic string, handler mqtt.MessageHandler) {
	p.subscribe(topic, qos, func(c mqtt.Client, msg mqtt.Message) {
		if msg.Retained() {
			p.log.Warn("mqtt: retained order ignored, send it without retain", "topic", msg.Topic())
			return
		}
		handler(c, msg)
	})
}

// SetupShutterCommandHandler subscribes to shutter commands from HA.
func (p *HAPublisher) SetupShutterCommandHandler(callback func(open bool), logger *slog.Logger) {
	topic := p.prefix + "/shutter/set"
	p.subscribeCommand(topic, func(_ mqtt.Client, msg mqtt.Message) {
		cmd := string(msg.Payload())
		logger.Info("shutter command received", "command", cmd)
		switch cmd {
		case "open", "OPEN":
			callback(true)
		case "close", "closed", "CLOSE":
			callback(false)
		}
	})
}

// SetupSatelliteShutterHandler subscribes to the shutter commands of every
// satellite camera, those paired later included.
func (p *HAPublisher) SetupSatelliteShutterHandler(callback func(sensorID int, open bool)) {
	p.subscribeCommand(p.prefix+"/camera/+/shutter/set", func(_ mqtt.Client, msg mqtt.Message) {
		if id, open, ok := satelliteShutterCommand(p.prefix, msg.Topic(), string(msg.Payload())); ok {
			callback(id, open)
		}
	})
}

func satelliteShutterCommand(prefix, topic, payload string) (id int, open, ok bool) {
	s, found := strings.CutPrefix(topic, prefix+"/camera/")
	s, cut := strings.CutSuffix(s, "/shutter/set")
	id, err := strconv.Atoi(s)
	if !found || !cut || err != nil || (payload != "open" && payload != "closed") {
		return 0, false, false
	}
	return id, payload == "open", true
}

// PublishState sends a sensor state update to MQTT.
func (p *HAPublisher) PublishState(ctx context.Context, sensor camera.Sensor) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sensor.Main {
		// PublishShutterState and PublishIVDetection tell the rest.
		read := mainState{Air: sensor.Air, Health: sensor.Health}
		if read == p.mainRead {
			return nil // a new reading has a new pointer
		}
		payload, err := json.Marshal(read)
		if err == nil {
			err = p.publish(ctx, cameraTopic(p.prefix), payload)
		}
		if err == nil {
			p.mainRead = read
		}
		return err
	}
	if sensor.Type == "CAM" && !p.satellites[sensor.ID] {
		// Paired since the start: publishAllDiscovery did not have it.
		for _, extra := range BuildExtraDiscoveryTopics(p.prefix, sensor) {
			if err := p.publish(ctx, extra.Topic, extra.Payload); err != nil {
				return err
			}
		}
		if p.satellites == nil {
			p.satellites = map[int]bool{}
		}
		p.satellites[sensor.ID] = true
	}

	payload, err := marshalState(sensor)
	if err != nil {
		return err
	}

	// First temperature of the sensor: its entity is created before the state
	// that feeds it.
	if sensor.Temperature != nil && !p.tempEntities[sensor.ID] {
		topic, d := temperatureDiscovery(p.prefix, sensor)
		if data, err := json.Marshal(d); err == nil && p.publish(ctx, topic, data) == nil {
			p.setTempEntity(sensor.ID)
		}
	}

	return p.publishHappening(ctx, stateTopic(p.prefix, sensor.ID), payload, happening(sensor))
}

func (p *HAPublisher) setTempEntity(sensorID int) {
	if p.tempEntities == nil {
		p.tempEntities = map[int]bool{}
	}
	p.tempEntities[sensorID] = true
}

// PublishDiscovery sends HA auto-discovery config for a sensor.
func (p *HAPublisher) PublishDiscovery(ctx context.Context, sensor camera.Sensor) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.publishDiscovery(ctx, sensor)
}

// publishDiscovery is the internal version (caller must hold mu).
func (p *HAPublisher) publishDiscovery(ctx context.Context, sensor camera.Sensor) error {
	topic, ok := buildDiscoveryTopic(sensor)
	if !ok {
		p.log.Debug("skipping discovery for unsupported sensor type", "type", sensor.Type, "id", sensor.ID)
		return nil
	}

	disc, _ := buildDiscoveryPayload(p.prefix, sensor)
	payload, err := json.Marshal(disc)
	if err != nil {
		return fmt.Errorf("marshal discovery: %w", err)
	}

	return p.publish(ctx, topic, payload)
}

// RemoveDiscovery removes a sensor from HA by publishing empty retained messages on all discovery topics.
func (p *HAPublisher) RemoveDiscovery(ctx context.Context, sensorID int) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Remove main entity + battery + temperature for all possible domains.
	for _, meta := range sensorTypeMap {
		topic := fmt.Sprintf("homeassistant/%s/%s/config", meta.domain, objectID("%d", sensorID))
		_ = p.publish(ctx, topic, []byte{})
	}
	_ = p.publish(ctx, batteryTopic(sensorID), []byte{})
	_ = p.publish(ctx, temperatureTopic(sensorID), []byte{})
	_ = p.publish(ctx, batteryLowTopic(sensorID), []byte{})
	for _, e := range satelliteEntities(p.prefix, camera.Sensor{ID: sensorID, Type: "CAM"}) {
		_ = p.publish(ctx, e.Topic, []byte{})
	}
	delete(p.satellites, sensorID)
	delete(p.tempEntities, sensorID)
	// Also clear the state topic
	_ = p.publish(ctx, fmt.Sprintf("%s/sensor/%d/state", p.prefix, sensorID), []byte{})
	return nil
}

// SetupSirenCommandHandler subscribes to siren command topics.
// callback receives (sensorID, "on" or "off").
func (p *HAPublisher) SetupSirenCommandHandler(sensors []camera.Sensor, callback func(sensorID int, command string), logger *slog.Logger) {
	for _, s := range sensors {
		if s.Type != "SRN" {
			continue
		}
		topic := fmt.Sprintf("%s/siren/%d/set", p.prefix, s.ID)
		sensorID := s.ID
		p.subscribeCommand(topic, func(_ mqtt.Client, msg mqtt.Message) {
			cmd := string(msg.Payload())
			logger.Info("siren command from HA", "command", cmd, "sensor_id", sensorID)
			if callback != nil {
				callback(sensorID, cmd)
			}
		})
	}
}

// Prefix returns the configured topic prefix.
func (p *HAPublisher) Prefix() string {
	return p.prefix
}

// IsConnected reports the live MQTT connection state (paho auto-reconnects in
// the background, so this can flip after Connect succeeded). paho's own
// IsConnected also says true while it is reconnecting.
func (p *HAPublisher) IsConnected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.client != nil && p.client.IsConnectionOpen()
}

// PublishRaw publishes a raw payload with retain. Use it for discovery
// configs and for state: those must survive a broker or Home Assistant
// restart, since a subscriber that reconnects has no other way to learn
// where things stand.
func (p *HAPublisher) PublishRaw(ctx context.Context, topic string, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.publish(ctx, topic, payload)
}

// PublishCommand publishes a one-shot command, never retained. It fails at
// once while the broker is away, and is not sent later.
//
// A command is an action, not a state. The broker replays a retained
// message to every subscriber that connects, so a retained ARM_AWAY makes
// Alarmo re-arm itself from a stale value on each Home Assistant restart —
// observed re-arming, and once triggering the siren.
func (p *HAPublisher) PublishCommand(_ context.Context, topic string, payload []byte) error {
	err := p.send(topic, payload, notRetained)
	if err != nil {
		p.missOrder(string(payload), err)
	}
	return err
}

// Close disconnects the MQTT client.
func (p *HAPublisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.client != nil && p.client.IsConnected() {
		// A clean DISCONNECT does not fire the last will: say it.
		p.settle()
		_ = p.send(statusTopic(p.prefix), []byte(statusOffline), retained)
		p.client.Disconnect(250)
	}
	return nil
}

// marshalState returns the JSON state payload for a sensor.
func marshalState(s camera.Sensor) ([]byte, error) {
	var v any
	switch s.Type {
	case "DWS":
		v = dwsState{Open: s.Open, Battery: s.Battery, Reachable: s.Reachable, Temperature: s.Temperature}
	case "PIR":
		v = pirState{Motion: s.Motion, Battery: s.Battery, Reachable: s.Reachable, Temperature: s.Temperature}
	case "SRN":
		v = srnState{Active: s.SirenState == "alert", State: s.SirenState, Battery: s.Battery, BatteryLow: s.BatteryLow, Reachable: s.Reachable, Temperature: s.Temperature}
	case "KPD":
		v = kpdState{Battery: s.Battery, Reachable: s.Reachable, Temperature: s.Temperature}
	case "CAM":
		c := camState{Human: s.Human, Pet: s.Pet, Reachable: s.Reachable, Air: s.Air, Health: s.Health, Host: s.Host, Version: s.Version}
		if s.ShutterOpen != nil {
			c.Shutter = shutterState(*s.ShutterOpen)
		}
		v = c
	default:
		return nil, fmt.Errorf("unknown sensor type: %s", s.Type)
	}
	return json.Marshal(v)
}
