// Package notify holds what the messages to people share (Discord, SMS):
// which news is urgent, and the words.
//
// Urgent is what must ring a phone: a possible intrusion, its end, someone
// seen while nobody should be there, and what keeps the alarm from working,
// a silent sensor or a siren's low battery. Discord mentions its users for
// it, an SMS goes by default.
package notify

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/caligone/openqiara/internal/camera"
)

// PersonQuiet is how long a person seen is not urgent news again: one
// walking by is seen many times.
const PersonQuiet = 5 * time.Minute

// AlarmUrgent tells whether the alarm going from prev to state is urgent.
// Its end is too: who was told of an intrusion wants to know, all the more
// if they did not turn the alarm off themselves.
func AlarmUrgent(prev, state string) bool {
	return goingOff(state) || state == "disarmed" && goingOff(prev)
}

func goingOff(state string) bool { return state == "pending" || state == "triggered" }

// SensorUrgent tells what is urgent in a sensor's change.
func SensorUrgent(old, s camera.Sensor) (batteryLow, silent bool) {
	low := func(s camera.Sensor) bool { return s.BatteryLow != nil && *s.BatteryLow }
	return low(s) && !low(old), old.Reachable && !s.Reachable
}

// ModeName names an armed state, Alarmo's own ones included.
func ModeName(state string) string {
	switch state {
	case "armed_away":
		return "absence"
	case "armed_night":
		return "nuit"
	case "armed_home":
		return "présence"
	case "armed_vacation":
		return "vacances"
	}
	return strings.TrimPrefix(state, "armed_")
}

// Away tells whether nobody should be home: someone seen then is news.
func Away(state string) bool {
	return state == "armed_away" || state == "armed_vacation" || goingOff(state)
}

// SensorName is the sensor's label, or what it is.
func SensorName(s camera.Sensor) string {
	if s.Label != "" {
		return s.Label
	}
	kind := map[string]string{
		"DWS": "Détecteur d'ouverture", "PIR": "Détecteur de mouvement",
		"SRN": "Sirène", "KPD": "Clavier", "CAM": "Caméra",
	}[s.Type]
	if kind == "" {
		kind = s.Type
	}
	return fmt.Sprintf("%s %d", kind, s.ID)
}

// NameOf names the sensor id, "" when it is not among sensors.
func NameOf(sensors []camera.Sensor, id int) string {
	i := slices.IndexFunc(sensors, func(s camera.Sensor) bool { return s.ID == id })
	if id == 0 || i < 0 {
		return ""
	}
	return SensorName(sensors[i])
}
