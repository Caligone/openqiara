package camera

import (
	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/health"
)

// Sensor represents a paired DomusRF sensor.
type Sensor struct {
	ID       int    `json:"id"`
	Type     string `json:"type"`      // "DWS", "PIR", "SRN", "KPD", "CAM"
	TypeName string `json:"type_name"` // e.g. "Node.DomusNode.HlDws"
	ItemID   string `json:"item_id"`   // hardware identifier
	Battery  int    `json:"battery"`   // percent, as fbxhome showed it
	// BatteryLow: siren only, the threshold is not known to suit the others.
	// Absent while unknown. Set by setBattery.
	BatteryLow *bool `json:"battery_low,omitempty"`
	Reachable  bool  `json:"reachable"`
	// Temperature in °C, nil until the sensor sent one.
	Temperature *int `json:"temperature,omitempty"`
	// Open (DWS) and Motion (PIR): nil until the sensor reports after a
	// start, the state is unknown till then.
	Open   *bool `json:"open,omitempty"`
	Motion *bool `json:"motion,omitempty"`
	// No tamper field: DomusRF sensors expose no usable tamper state (issue #30).
	KPDState string `json:"kpd_state,omitempty"` // KPD: "disarmed", "armed_away", "armed_night"
	// SirenState is what the siren reports: off, test, exit_delay, armed,
	// entry_delay, alert, alert_over (alert ended, still set off).
	SirenState string `json:"siren_state,omitempty"`
	// Main (CAM): the camera openqiarad runs on, not a satellite.
	Main bool `json:"main,omitempty"`
	// ShutterOpen (CAM): nil until a satellite camera tells.
	ShutterOpen *bool `json:"shutter_open,omitempty"`
	// Human and Pet (CAM): one is in sight; nil until a satellite camera
	// announces itself.
	Human *bool `json:"human,omitempty"`
	Pet   *bool `json:"pet,omitempty"`
	// Air (CAM): what the camera's air sensor last read.
	Air *airquality.Air `json:"air,omitempty"`
	// Health (CAM): how the camera itself is doing.
	Health *health.Health `json:"health,omitempty"`
	// Host and Version (satellite CAM): where it serves its video, while it announces
	// itself, and what it runs.
	Host     string `json:"host,omitempty"`
	Version  string `json:"version,omitempty"`
	LastSeen int64  `json:"last_seen"`
	Label    string `json:"label,omitempty"` // user-defined name
}

// lowBatteryPercent is where a siren's battery is low (#99).
const lowBatteryPercent = 20

// setBattery sets the level and, for a siren, whether it is low. 0 is a
// level never reported: unknown, not empty. Call it only when the level
// changes: a new pointer each time would republish an unchanged sensor.
func (s *Sensor) setBattery(pct int) {
	s.Battery, s.BatteryLow = pct, nil
	if s.Type == "SRN" && pct > 0 {
		low := pct <= lowBatteryPercent
		s.BatteryLow = &low
	}
}

// StateKnown tells whether the sensor has a state to publish: a door or
// motion sensor has none until it reports after a start.
func (s Sensor) StateKnown() bool {
	switch s.Type {
	case "DWS":
		return s.Open != nil
	case "PIR":
		return s.Motion != nil
	}
	return true
}

// SensorEvent is emitted when a sensor state changes.
type SensorEvent struct {
	SensorID int
	Sensor   Sensor
	// SirenReport: the siren just reported its state (Sensor.SirenState);
	// other events of a siren carry its last report.
	SirenReport bool
}

// NodeType maps sensor short types to the model prefix of their pairing
// beacon (e.g. HOMELABDWS00ACFD).
var NodeType = map[string]string{
	"DWS": "HOMELABDWS",
	"PIR": "HOMELABPIR",
	"SRN": "HOMELABSRN",
	"KPD": "HOMELABKPD",
	"CAM": "HOMELABCAM", // a satellite camera (#96)
}
