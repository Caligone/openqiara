package publisher

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/mqtt"
)

// MQTTPublisher wraps the existing HAPublisher to implement the Publisher interface.
type MQTTPublisher struct {
	pub *mqtt.HAPublisher
	cfg mqtt.Config
	log *slog.Logger

	// PublishAlarmEntity controls whether HA auto-discovery publishes an
	// alarm_control_panel entity for openqiara. Set to false when running
	// in "alarmo" mode so Alarmo is the only alarm entity in HA.
	PublishAlarmEntity bool
}

// NewMQTTPublisher creates a new MQTT publisher adapter.
// publishAlarmEntity controls whether the alarm_control_panel discovery
// is published (standalone mode) or skipped (alarmo mode).
func NewMQTTPublisher(cfg mqtt.Config, logger *slog.Logger) *MQTTPublisher {
	return &MQTTPublisher{
		pub:                mqtt.NewHAPublisher(logger),
		cfg:                cfg,
		log:                logger,
		PublishAlarmEntity: true,
	}
}

// HAPublisher returns the underlying HAPublisher for backward compatibility.
func (m *MQTTPublisher) HAPublisher() *mqtt.HAPublisher {
	return m.pub
}

// IsConnected reports the live MQTT connection state.
func (m *MQTTPublisher) IsConnected() bool {
	return m.pub.IsConnected()
}

func (m *MQTTPublisher) Start(ctx context.Context, sensors []camera.Sensor, cmds *CommandHandler) error {
	if err := m.pub.Connect(ctx, m.cfg, sensors); err != nil {
		return err
	}

	// The alarm is the camera's, keypad or not. The first keypad only names
	// the panel's discovery topic, as it always has: under another one, HA
	// would drop the panel's name and room.
	kpdID := 0
	if i := slices.IndexFunc(sensors, func(s camera.Sensor) bool { return s.Type == "KPD" }); i >= 0 {
		kpdID = sensors[i].ID
	}

	// Publish alarm discovery only in standalone mode. In alarmo mode
	// we don't want a duplicate alarm_control_panel entity in HA.
	if m.PublishAlarmEntity {
		// No initial state here: a hardcoded "disarmed" made HA see a
		// phantom disarm at every boot (#58). main publishes the real
		// state after the alarm engine starts, and on every connect.
		if err := m.pub.PublishAlarmDiscovery(ctx, kpdID); err != nil {
			m.log.Warn("alarm discovery failed", "error", err)
		}
	} else {
		// Remove any stale discovery from a previous standalone run.
		for _, id := range []int{0, kpdID} {
			if err := m.pub.RemoveAlarmDiscovery(ctx, id); err != nil {
				m.log.Debug("alarm discovery removal failed", "error", err)
			}
		}
	}

	// Subscribe to alarm commands from HA
	if cmds != nil && cmds.OnAlarmCommand != nil {
		m.pub.SetupAlarmCommandHandler(func(command string) {
			var state string
			switch command {
			case "ARM_AWAY":
				state = "armed_away"
			case "ARM_NIGHT":
				state = "armed_night"
			case "DISARM":
				state = "disarmed"
			default:
				return
			}
			cmds.OnAlarmCommand(state)
		}, m.log)
	}

	// Subscribe to siren commands
	if cmds != nil && cmds.OnSirenCommand != nil {
		m.pub.SetupSirenCommandHandler(sensors, func(sensorID int, command string) {
			on := strings.Contains(command, "true") || strings.Contains(command, "ON")
			cmds.OnSirenCommand(sensorID, on)
		}, m.log)
	}

	return nil
}

func (m *MQTTPublisher) PublishSensorState(ctx context.Context, sensor camera.Sensor) error {
	return m.pub.PublishState(ctx, sensor)
}

func (m *MQTTPublisher) PublishAlarmState(ctx context.Context, state string) error {
	return m.pub.PublishAlarmState(ctx, state)
}

func (m *MQTTPublisher) Close() error {
	return m.pub.Close()
}
