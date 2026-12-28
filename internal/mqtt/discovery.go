package mqtt

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caligone/openqiara/internal/airquality"
	"github.com/caligone/openqiara/internal/camera"
)

// cameraID tells cameras sharing a broker apart (#94). Empty, the ids are
// those of a single camera, as before: entities and Alarmo keep theirs.
var cameraID string

// SetCameraID records the camera's id. To be called before the publisher
// starts.
func SetCameraID(id string) { cameraID = id }

// objectID is an id of ours in Home Assistant (unique_id, device, discovery
// object), made unique per camera when it has an id.
func objectID(format string, args ...any) string {
	id := fmt.Sprintf(format, args...)
	if cameraID != "" {
		return "openqiara_" + cameraID + "_" + id
	}
	return "openqiara_" + id
}

// displayName is a name shown in Home Assistant, with the camera's id when
// it has one: two devices of the same name are hard to tell apart there.
func displayName(name string) string {
	if cameraID != "" {
		return name + " (" + cameraID + ")"
	}
	return name
}

// clientID is the MQTT client id: two clients with the same one would have
// the broker drop each in turn.
func clientID() string {
	if cameraID != "" {
		return "openqiara_" + cameraID
	}
	return "openqiara"
}

// TopicPrefix is the prefix of the camera's MQTT topics. Two cameras on
// the default prefix would share their state and command topics: a camera
// with an id gets its own. A custom prefix is kept as is.
func TopicPrefix(prefix, cameraID string) string {
	if prefix == "" {
		prefix = "openqiara"
	}
	if cameraID != "" && prefix == "openqiara" {
		return "openqiara_" + cameraID
	}
	return prefix
}

// cameraDeviceID is the identifier of the camera's device in Home Assistant.
func cameraDeviceID() string { return objectID("camera") }

// cameraVersion is the daemon's version, shown as the camera device's
// sw_version.
var cameraVersion string

// SetCameraVersion records the version published in the camera's device block.
// To be called before the publisher starts.
func SetCameraVersion(v string) { cameraVersion = v }

// cameraDevice is the camera's own device block.
func cameraDevice() haDevice {
	return haDevice{
		Identifiers:  []string{cameraDeviceID()},
		Name:         displayName("OpenQiara Caméra"),
		Manufacturer: "Qiara/Cofidur",
		Model:        "HOMELABCAM",
		SWVersion:    cameraVersion,
	}
}

// sensorMeta describes how a sensor type maps to HA auto-discovery.
type sensorMeta struct {
	domain      string // HA domain: "binary_sensor", "siren"
	deviceClass string // HA device_class or ""
	stateField  string // JSON field used in value_template
}

var sensorTypeMap = map[string]sensorMeta{
	"DWS": {domain: "binary_sensor", deviceClass: "opening", stateField: "open"},
	"PIR": {domain: "binary_sensor", deviceClass: "motion", stateField: "motion"},
	"SRN": {domain: "siren", deviceClass: "", stateField: "active"},
}

func sensorDisplayName(sensor camera.Sensor) string {
	if sensor.Label != "" {
		return sensor.Label
	}
	if sensor.Type == "CAM" {
		return displayName(fmt.Sprintf("OpenQiara Caméra %d", sensor.ID))
	}
	return displayName(fmt.Sprintf("OpenQiara %s %d", sensor.Type, sensor.ID))
}

func sensorDevice(sensor camera.Sensor) haDevice {
	return haDevice{
		Identifiers:  []string{objectID("%d", sensor.ID)},
		Name:         sensorDisplayName(sensor),
		Manufacturer: "Qiara/Cofidur",
		Model:        modelForType(sensor.Type),
		// The camera is the sensors' hub: Home Assistant draws the link.
		ViaDevice: cameraDeviceID(),
	}
}

// buildDiscoveryTopic returns the HA auto-discovery config topic for a sensor.
func buildDiscoveryTopic(sensor camera.Sensor) (string, bool) {
	meta, ok := sensorTypeMap[sensor.Type]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("homeassistant/%s/%s/config", meta.domain, objectID("%d", sensor.ID)), true
}

// buildDiscoveryPayload returns the HA auto-discovery JSON payload for a sensor.
func buildDiscoveryPayload(prefix string, sensor camera.Sensor) (discoveryPayload, bool) {
	meta, ok := sensorTypeMap[sensor.Type]
	if !ok {
		return discoveryPayload{}, false
	}

	typeLower := strings.ToLower(sensor.Type)
	uniqueID := objectID("%s_%d", typeLower, sensor.ID)
	name := sensorDisplayName(sensor)
	st := stateTopic(prefix, sensor.ID)
	// A state left out (a door not heard since the start) renders nothing:
	// Home Assistant then keeps the entity as it is.
	valueTemplate := fmt.Sprintf("{{ value_json.%[1]s | lower if value_json.%[1]s is defined else '' }}", meta.stateField)

	p := discoveryPayload{
		Name:                   name,
		UniqueID:               uniqueID,
		DeviceClass:            meta.deviceClass,
		StateTopic:             st,
		ValueTemplate:          valueTemplate,
		PayloadOn:              "true",
		PayloadOff:             "false",
		JSONAttributesTopic:    st,
		JSONAttributesTemplate: `{"battery": {{ value_json.battery }}, "reachable": {{ value_json.reachable | lower }}}`,
		Availability:           sensorAvailability(prefix, sensor.ID),
		Device:                 sensorDevice(sensor),
	}

	if sensor.Type == "SRN" {
		p.CommandTopic = fmt.Sprintf("%s/siren/%d/set", prefix, sensor.ID)
		// The MQTT siren reads its state through state_value_template only:
		// value_template is ignored, so the state was never understood.
		p.ValueTemplate = ""
		p.StateValueTemplate = "{{ value_json.active | lower }}"
		// state: alert_over is an alarm set off that no longer wails.
		p.JSONAttributesTemplate = `{"battery": {{ value_json.battery }}, "reachable": {{ value_json.reachable | lower }}, "state": "{{ value_json.state | default('') }}"}`
		p.PayloadOn = "true"
		p.PayloadOff = "false"
		no := false
		p.SupportVolumeSet, p.SupportDuration = &no, &no
	}

	return p, true
}

// ExtraDiscovery holds a topic and its JSON payload bytes.
type ExtraDiscovery struct {
	Topic   string
	Payload []byte
}

// BuildExtraDiscoveryTopics returns additional HA discovery configs (battery, temperature), JSON-encoded.
func BuildExtraDiscoveryTopics(prefix string, sensor camera.Sensor) []ExtraDiscovery {
	extras := buildExtraDiscoveryTopics(prefix, sensor)
	result := make([]ExtraDiscovery, 0, len(extras))
	for _, e := range extras {
		data, err := json.Marshal(e.Payload)
		if err != nil {
			continue
		}
		result = append(result, ExtraDiscovery{Topic: e.Topic, Payload: data})
	}
	return result
}

// extraEntity is one more entity of a sensor's device.
type extraEntity struct {
	Topic   string
	Payload discoveryPayload
}

// satelliteEntities are a satellite camera's: its shutter, and who is in
// sight. The hub speaks for it (#96).
func satelliteEntities(prefix string, sensor camera.Sensor) []extraEntity {
	entity := func(domain, field, name, class, on, off string) extraEntity {
		id := objectID("cam_%d_%s", sensor.ID, field)
		return extraEntity{
			Topic: "homeassistant/" + domain + "/" + id + "/config",
			Payload: discoveryPayload{
				Name:          name,
				UniqueID:      id,
				DeviceClass:   class,
				StateTopic:    stateTopic(prefix, sensor.ID),
				ValueTemplate: fmt.Sprintf("{{ value_json.%[1]s | lower if value_json.%[1]s is defined else '' }}", field),
				PayloadOn:     on,
				PayloadOff:    off,
				Availability:  sensorAvailability(prefix, sensor.ID),
				Device:        sensorDevice(sensor),
			},
		}
	}
	shutter := entity("switch", "shutter", "Cache", "", "open", "closed")
	shutter.Payload.CommandTopic = fmt.Sprintf("%s/camera/%d/shutter/set", prefix, sensor.ID)
	return append([]extraEntity{
		shutter,
		entity("binary_sensor", "human", "Humain détecté", "motion", "true", "false"),
		entity("binary_sensor", "pet", "Animal détecté", "occupancy", "true", "false"),
	}, readingEntities(prefix, sensor)...)
}

// airQualities names the vendor's levels in Home Assistant.
var airQualities = map[string]string{"excellent": "Très bonne", "good": "Bonne", "moderate": "Correcte", "poor": "Mauvaise", "unhealthy": "Très mauvaise"}

// cameraTopic carries what the main camera reads; a satellite's is in its
// state.
func cameraTopic(prefix string) string { return prefix + "/camera/state" }

// readingEntities are what a camera reads of its air and of itself, the same
// for the main camera and a satellite. The CO₂ is an estimate, as its name
// says.
func readingEntities(prefix string, sensor camera.Sensor) []extraEntity {
	topic, availability, device, base := stateTopic(prefix, sensor.ID), sensorAvailability(prefix, sensor.ID), sensorDevice(sensor), objectID("cam_%d", sensor.ID)
	if sensor.Main {
		topic, availability, device, base = cameraTopic(prefix), cameraAvailability(prefix), cameraDevice(), cameraDeviceID()
	}
	entity := func(id, group, field string, p discoveryPayload) extraEntity {
		p.UniqueID, p.StateTopic, p.Availability, p.Device = base+"_"+id, topic, availability, device
		value := "(value_json." + group + " | default({}))." + field
		if p.DeviceClass == "enum" {
			var names []string
			for _, q := range airquality.Qualities {
				names = append(names, "'"+q+"': '"+airQualities[q]+"'")
				p.Options = append(p.Options, airQualities[q])
			}
			value = "{" + strings.Join(names, ", ") + "}[" + value + "]"
		}
		// None, not "": Home Assistant logs a warning for an empty level or
		// date, at every state of a satellite that has none to tell.
		p.ValueTemplate = "{{ " + value + " | default(none) }}"
		if group == "health" {
			p.EntityCategory = "diagnostic"
		}
		return extraEntity{Topic: "homeassistant/sensor/" + p.UniqueID + "/config", Payload: p}
	}
	measure := func(name, class, unit string) discoveryPayload {
		return discoveryPayload{Name: name, DeviceClass: class, UnitOfMeasurement: unit, StateClass: "measurement"}
	}
	return []extraEntity{
		entity("air_quality", "air", "quality", discoveryPayload{Name: "Qualité de l'air", DeviceClass: "enum"}),
		entity("air_eco2", "air", "eco2", measure("CO₂ équivalent", "carbon_dioxide", "ppm")),
		entity("air_tvoc", "air", "tvoc", measure("Composés organiques volatils", "volatile_organic_compounds_parts", "ppb")),
		entity("cpu_temp", "health", "cpu_temp", measure("Température du processeur", "temperature", "°C")),
		entity("memory", "health", "memory_mb", measure("Mémoire disponible", "data_size", "MB")),
		entity("data_used", "health", "data_used", measure("Place occupée (/data)", "", "%")),
		entity("media_used", "health", "media_used", measure("Place occupée (/media)", "", "%")),
		entity("booted_at", "health", "booted_at", discoveryPayload{Name: "Dernier démarrage", DeviceClass: "timestamp"}),
	}
}

// buildExtraDiscoveryTopics returns additional HA discovery configs (battery, temperature).
func buildExtraDiscoveryTopics(prefix string, sensor camera.Sensor) []extraEntity {
	if sensor.Main {
		return readingEntities(prefix, sensor) // shutter, human and pet (IV) have their own
	}
	if sensor.Type == "CAM" {
		return satelliteEntities(prefix, sensor)
	}
	st := stateTopic(prefix, sensor.ID)
	device := sensorDevice(sensor)
	typeLower := strings.ToLower(sensor.Type)

	var extras []extraEntity

	// Named by what they are only: Home Assistant puts the device name in
	// front, with the sensor's name in the entity name too it came twice.

	// Battery sensor
	extras = append(extras, extraEntity{
		Topic: batteryTopic(sensor.ID),
		Payload: discoveryPayload{
			Name:                "Batterie",
			UniqueID:            objectID("%s_%d_battery", typeLower, sensor.ID),
			DeviceClass:         "battery",
			UnitOfMeasurement:   "%",
			StateTopic:          st,
			ValueTemplate:       "{{ value_json.battery }}",
			JSONAttributesTopic: st,
			Availability:        sensorAvailability(prefix, sensor.ID),
			Device:              device,
		},
	})

	// Low battery: the siren only, see camera.Sensor.BatteryLow.
	// The form Home Assistant expects for an alert (badges, battery
	// dashboards), the threshold being the server's (#99).
	if sensor.Type == "SRN" {
		extras = append(extras, extraEntity{
			Topic: batteryLowTopic(sensor.ID),
			Payload: discoveryPayload{
				Name:          "Pile faible",
				UniqueID:      objectID("%s_%d_battery_low", typeLower, sensor.ID),
				DeviceClass:   "battery",
				StateTopic:    st,
				ValueTemplate: "{{ value_json.battery_low | lower if value_json.battery_low is defined else None }}",
				PayloadOn:     "true",
				PayloadOff:    "false",
				Availability:  sensorAvailability(prefix, sensor.ID),
				Device:        device,
			},
		})
	}

	// Temperature sensor: only for a sensor that has sent one. The motion
	// detector and the keypad may never, and an entity that stays unknown for
	// good is noise: PublishState creates it with the first reading.
	if sensor.Temperature != nil {
		topic, payload := temperatureDiscovery(prefix, sensor)
		extras = append(extras, extraEntity{Topic: topic, Payload: payload})
	}

	return extras
}

// temperatureDiscovery is the temperature entity of a sensor that reports one.
func temperatureDiscovery(prefix string, sensor camera.Sensor) (string, discoveryPayload) {
	st := stateTopic(prefix, sensor.ID)
	return temperatureTopic(sensor.ID), discoveryPayload{
		Name:                "Température",
		UniqueID:            objectID("%s_%d_temperature", strings.ToLower(sensor.Type), sensor.ID),
		DeviceClass:         "temperature",
		UnitOfMeasurement:   "°C",
		StateTopic:          st,
		ValueTemplate:       "{{ value_json.temperature if value_json.temperature is defined else None }}",
		JSONAttributesTopic: st,
		Availability:        sensorAvailability(prefix, sensor.ID),
		Device:              sensorDevice(sensor),
	}
}

func batteryLowTopic(sensorID int) string {
	return fmt.Sprintf("homeassistant/binary_sensor/%s/config", objectID("%d_battery_low", sensorID))
}

func batteryTopic(sensorID int) string {
	return fmt.Sprintf("homeassistant/sensor/%s/config", objectID("%d_battery", sensorID))
}

func temperatureTopic(sensorID int) string {
	return fmt.Sprintf("homeassistant/sensor/%s/config", objectID("%d_temperature", sensorID))
}

func modelForType(sensorType string) string {
	models := map[string]string{
		"DWS": "HOMELABDWS",
		"PIR": "HOMELABPIR",
		"SRN": "HOMELABSRN",
		"KPD": "HOMELABKPD",
		"CAM": "HOMELABCAM",
	}
	if m, ok := models[sensorType]; ok {
		return m
	}
	return sensorType
}

func stateTopic(prefix string, sensorID int) string {
	return fmt.Sprintf("%s/sensor/%d/state", prefix, sensorID)
}

// CameraDiscoveryPayload is not used — HLS streams should be added
// as generic camera in HA with URL: http://<camera_ip>:8080/stream/HLS_TEST.m3u8

// ShutterDiscoveryPayload returns the HA auto-discovery config for the camera shutter as a switch.
func ShutterDiscoveryPayload(prefix string) (string, []byte) {
	topic := "homeassistant/switch/" + objectID("shutter") + "/config"
	payload := discoveryPayload{
		Name:          displayName("OpenQiara Shutter"),
		UniqueID:      objectID("shutter"),
		StateTopic:    prefix + "/shutter/state",
		CommandTopic:  prefix + "/shutter/set",
		ValueTemplate: "{{ value_json.state }}",
		PayloadOn:     "open",
		PayloadOff:    "closed",
		Availability:  cameraAvailability(prefix),
		Device:        cameraDevice(),
	}
	data, _ := json.Marshal(payload)
	return topic, data
}

// IVDetectionDiscoveryPayload retourne la config auto-discovery HA pour
// un binary_sensor de détection IntelliVision (humain ou animal).
//
// kind est "human" ou "pet" — utilisé pour le suffixe topic + unique_id
// + nom convivial + device_class HA (motion/occupancy).
func IVDetectionDiscoveryPayload(prefix, kind string) (string, []byte) {
	name := "Humain détecté"
	deviceClass := "motion"
	if kind == "pet" {
		name = "Animal détecté"
		deviceClass = "occupancy"
	}
	topic := "homeassistant/binary_sensor/" + objectID("iv_%s", kind) + "/config"
	payload := discoveryPayload{
		Name:                   name,
		UniqueID:               objectID("iv_%s", kind),
		DeviceClass:            deviceClass,
		StateTopic:             prefix + "/iv/" + kind + "/state",
		ValueTemplate:          "{{ value_json.detected | lower }}",
		PayloadOn:              "true",
		PayloadOff:             "false",
		JSONAttributesTopic:    prefix + "/iv/" + kind + "/state",
		Availability:           cameraAvailability(prefix),
		JSONAttributesTemplate: "{\"confidence\": {{ value_json.confidence }}, \"object_id\": \"{{ value_json.object_id }}\"}",
		Device:                 cameraDevice(),
	}
	data, _ := json.Marshal(payload)
	return topic, data
}
