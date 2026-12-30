package mqtt

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	paho "github.com/eclipse/paho.mqtt.golang"
)

// alarmDiscoveryPayload is the HA MQTT auto-discovery config for alarm_control_panel.
type alarmDiscoveryPayload struct {
	Name          string   `json:"name"`
	UniqueID      string   `json:"unique_id"`
	StateTopic    string   `json:"state_topic"`
	CommandTopic  string   `json:"command_topic"`
	CodeArmReq    bool     `json:"code_arm_required"`
	CodeDisarmReq bool     `json:"code_disarm_required"`
	Device        haDevice `json:"device"`
}

// PublishAlarmDiscovery publishes HA auto-discovery for the alarm panel. kpdID
// is the first keypad's, 0 without one: see alarmTopic.
func (p *HAPublisher) PublishAlarmDiscovery(ctx context.Context, kpdID int) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	disc := alarmDiscoveryPayload{
		Name:          displayName("OpenQiara Alarm"),
		UniqueID:      objectID("alarm"),
		StateTopic:    fmt.Sprintf("%s/alarm/state", p.prefix),
		CommandTopic:  fmt.Sprintf("%s/alarm/set", p.prefix),
		CodeArmReq:    false,
		CodeDisarmReq: false,
		Device: haDevice{
			Identifiers:  []string{objectID("alarm")},
			Name:         displayName("OpenQiara Alarm"),
			Manufacturer: "OpenQiara",
			Model:        "DomusRF Alarm",
		},
	}

	payload, err := json.Marshal(disc)
	if err != nil {
		return fmt.Errorf("marshal alarm discovery: %w", err)
	}

	return p.publish(ctx, alarmTopic(kpdID), payload)
}

// RemoveAlarmDiscovery publishes an empty retained payload on the alarm
// discovery topic, which instructs HA to forget the entity. Used when
// switching from standalone to alarmo mode.
func (p *HAPublisher) RemoveAlarmDiscovery(ctx context.Context, kpdID int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.publish(ctx, alarmTopic(kpdID), []byte(""))
}

// alarmTopic is the panel's discovery topic. It bears the first keypad's ID,
// for those who have it in HA already: moved, HA would forget what they set.
func alarmTopic(kpdID int) string {
	id := objectID("alarm")
	if kpdID != 0 {
		id = objectID("%d", kpdID)
	}
	return fmt.Sprintf("homeassistant/alarm_control_panel/%s/config", id)
}

// PublishAlarmState publishes the current alarm state.
// action should be one of: "disarmed", "armed_away", "armed_night", "triggered"
func (p *HAPublisher) PublishAlarmState(ctx context.Context, action string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	topic := fmt.Sprintf("%s/alarm/state", p.prefix)
	set := ""
	if action == "triggered" {
		set = "Alarme déclenchée"
	}
	return p.publishHappening(ctx, topic, []byte(action), set)
}

// SetupAlarmCommandHandler subscribes to the command topic and calls the callback
// when HA sends a command (e.g., arm_away, disarm).
func (p *HAPublisher) SetupAlarmCommandHandler(callback func(command string), logger *slog.Logger) {
	topic := fmt.Sprintf("%s/alarm/set", p.prefix)
	handler := func(_ paho.Client, msg paho.Message) {
		cmd := string(msg.Payload())
		logger.Info("alarm command received", "command", cmd, "topic", msg.Topic())
		if callback != nil {
			callback(cmd)
		}
	}

	p.subscribeCommand(topic, handler)
}
