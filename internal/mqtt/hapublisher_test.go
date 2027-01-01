package mqtt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/caligone/openqiara/internal/camera"
)

func TestBuildDiscoveryTopic_DWS(t *testing.T) {
	s := camera.Sensor{ID: 33, Type: "DWS"}
	topic, ok := buildDiscoveryTopic(s)
	if !ok {
		t.Fatal("expected ok=true for DWS")
	}
	want := "homeassistant/binary_sensor/openqiara_33/config"
	if topic != want {
		t.Errorf("got %q, want %q", topic, want)
	}
}

func TestBuildDiscoveryTopic_PIR(t *testing.T) {
	s := camera.Sensor{ID: 7, Type: "PIR"}
	topic, ok := buildDiscoveryTopic(s)
	if !ok {
		t.Fatal("expected ok=true for PIR")
	}
	want := "homeassistant/binary_sensor/openqiara_7/config"
	if topic != want {
		t.Errorf("got %q, want %q", topic, want)
	}
}

func TestBuildDiscoveryTopic_SRN(t *testing.T) {
	s := camera.Sensor{ID: 1, Type: "SRN"}
	topic, ok := buildDiscoveryTopic(s)
	if !ok {
		t.Fatal("expected ok=true for SRN")
	}
	want := "homeassistant/siren/openqiara_1/config"
	if topic != want {
		t.Errorf("got %q, want %q", topic, want)
	}
}

func TestBuildDiscoveryTopic_KPD_Unsupported(t *testing.T) {
	s := camera.Sensor{ID: 5, Type: "KPD"}
	_, ok := buildDiscoveryTopic(s)
	if ok {
		t.Error("expected ok=false for KPD (events only, no discovery)")
	}
}

func TestBuildDiscoveryPayload_DWS(t *testing.T) {
	s := camera.Sensor{ID: 33, Type: "DWS"}
	p, ok := buildDiscoveryPayload("openqiara", s)
	if !ok {
		t.Fatal("expected ok=true")
	}

	if p.UniqueID != "openqiara_dws_33" {
		t.Errorf("unique_id = %q", p.UniqueID)
	}
	if p.DeviceClass != "opening" {
		t.Errorf("device_class = %q", p.DeviceClass)
	}
	if p.StateTopic != "openqiara/sensor/33/state" {
		t.Errorf("state_topic = %q", p.StateTopic)
	}
	if p.ValueTemplate != "{{ value_json.open | lower if value_json.open is defined else '' }}" {
		t.Errorf("value_template = %q", p.ValueTemplate)
	}
	if p.Device.Manufacturer != "Qiara/Cofidur" {
		t.Errorf("manufacturer = %q", p.Device.Manufacturer)
	}
	if p.Device.Model != "HOMELABDWS" {
		t.Errorf("model = %q, want HOMELABDWS", p.Device.Model)
	}
}

func TestBuildDiscoveryPayload_CustomPrefix(t *testing.T) {
	s := camera.Sensor{ID: 10, Type: "PIR"}
	p, ok := buildDiscoveryPayload("myprefix", s)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if p.StateTopic != "myprefix/sensor/10/state" {
		t.Errorf("state_topic = %q, want myprefix/sensor/10/state", p.StateTopic)
	}
}

func TestMarshalState_DWS(t *testing.T) {
	s := camera.Sensor{ID: 33, Type: "DWS", Open: new(true), Battery: 85, Reachable: true}
	data, err := marshalState(s)
	if err != nil {
		t.Fatal(err)
	}

	var got dwsState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Open == nil || !*got.Open {
		t.Errorf("open = %v, want true", got.Open)
	}
	if got.Battery != 85 {
		t.Errorf("battery = %d, want 85", got.Battery)
	}
	if !got.Reachable {
		t.Error("expected reachable=true")
	}
}

func TestMarshalState_PIR(t *testing.T) {
	s := camera.Sensor{ID: 7, Type: "PIR", Motion: new(true), Battery: 50, Reachable: true}
	data, err := marshalState(s)
	if err != nil {
		t.Fatal(err)
	}

	var got pirState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Motion == nil || !*got.Motion {
		t.Errorf("motion = %v, want true", got.Motion)
	}
}

// TestMarshalState_UnreportedLeavesStateOut: a door or motion sensor not
// heard since the start publishes its battery and reachability, not a
// state: an "open": false would close, in Home Assistant, a door left open.
func TestMarshalState_UnreportedLeavesStateOut(t *testing.T) {
	for _, tc := range []struct {
		typ, field string
	}{{"DWS", "open"}, {"PIR", "motion"}} {
		data, err := marshalState(camera.Sensor{ID: 46, Type: tc.typ, Battery: 100, Reachable: false})
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if _, ok := got[tc.field]; ok {
			t.Errorf("%s payload %s: %q published before any report", tc.typ, data, tc.field)
		}
		if got["battery"] != float64(100) || got["reachable"] != false {
			t.Errorf("%s payload %s: want battery 100 and reachable false", tc.typ, data)
		}
	}
}

func TestMarshalState_SRN(t *testing.T) {
	s := camera.Sensor{ID: 1, Type: "SRN", Battery: 100, Reachable: true}
	data, err := marshalState(s)
	if err != nil {
		t.Fatal(err)
	}

	var got srnState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Battery != 100 {
		t.Errorf("battery = %d, want 100", got.Battery)
	}
	if !got.Reachable {
		t.Error("expected reachable=true")
	}
	if got.Active || got.State != "" {
		t.Errorf("active = %v, state = %q: a siren that reported nothing is off", got.Active, got.State)
	}

	// Active while it wails only; an alarm over keeps its state.
	for state, active := range map[string]bool{"alert": true, "alert_over": false, "armed": false} {
		data, _ := marshalState(camera.Sensor{ID: 1, Type: "SRN", SirenState: state})
		var got srnState
		_ = json.Unmarshal(data, &got)
		if got.Active != active || got.State != state {
			t.Errorf("%s: got %+v, want active %v", state, got, active)
		}
	}
}

func TestMarshalState_KPD(t *testing.T) {
	s := camera.Sensor{ID: 5, Type: "KPD", Battery: 70}
	data, err := marshalState(s)
	if err != nil {
		t.Fatal(err)
	}

	var got kpdState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Battery != 70 {
		t.Errorf("battery = %d, want 70", got.Battery)
	}
}

func TestMarshalState_Unknown(t *testing.T) {
	s := camera.Sensor{ID: 99, Type: "XYZ"}
	_, err := marshalState(s)
	if err == nil {
		t.Error("expected error for unknown type")
	}
}

func TestStateTopic(t *testing.T) {
	got := stateTopic("openqiara", 33)
	want := "openqiara/sensor/33/state"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestModelForType(t *testing.T) {
	tests := []struct {
		typ  string
		want string
	}{
		{"DWS", "HOMELABDWS"},
		{"PIR", "HOMELABPIR"},
		{"SRN", "HOMELABSRN"},
		{"KPD", "HOMELABKPD"},
		{"???", "???"},
	}
	for _, tt := range tests {
		if got := modelForType(tt.typ); got != tt.want {
			t.Errorf("modelForType(%q) = %q, want %q", tt.typ, got, tt.want)
		}
	}
}

// TestHAPublisher_ImplementsPublisher checks that HAPublisher satisfies the interface.
func TestHAPublisher_ImplementsPublisher(t *testing.T) {
	var _ Publisher = (*HAPublisher)(nil)
}

// The camera's own entities follow <prefix>/status. A sensor's entities
// follow its own radio link, never the camera's status: Alarmo would see
// every sensor unavailable when the broker coughs (#90).
func TestAvailability(t *testing.T) {
	_, shutter := ShutterDiscoveryPayload("openqiara")
	_, iv := IVDetectionDiscoveryPayload("openqiara", "human")
	for name, raw := range map[string][]byte{"shutter": shutter, "iv": iv} {
		var m struct {
			Availability []availabilityItem `json:"availability"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		want := availabilityItem{Topic: "openqiara/status", PayloadAvailable: "online", PayloadNotAvailable: "offline"}
		if len(m.Availability) != 1 || m.Availability[0] != want {
			t.Errorf("%s: availability = %+v, want [%+v]", name, m.Availability, want)
		}
	}

	for _, typ := range []string{"DWS", "PIR", "SRN", "KPD"} {
		s := camera.Sensor{ID: 1, Type: typ, Temperature: new(20)}
		var all []discoveryPayload
		if p, ok := buildDiscoveryPayload("openqiara", s); ok {
			all = append(all, p)
		}
		for _, e := range buildExtraDiscoveryTopics("openqiara", s) {
			all = append(all, e.Payload)
		}
		for _, p := range all {
			if len(p.Availability) != 1 || p.Availability[0].Topic != "openqiara/sensor/1/state" {
				t.Errorf("%s %s: availability = %+v, want the sensor's state topic only", typ, p.UniqueID, p.Availability)
			}
		}
	}
}

func TestDiscoveryMetadata(t *testing.T) {
	SetCameraVersion("1.2.3")
	t.Cleanup(func() { SetCameraVersion("") })

	// The siren reads its state through state_value_template only.
	srn, _ := buildDiscoveryPayload("openqiara", camera.Sensor{ID: 1, Type: "SRN"})
	if srn.StateValueTemplate == "" || srn.ValueTemplate != "" {
		t.Errorf("siren templates: state=%q value=%q", srn.StateValueTemplate, srn.ValueTemplate)
	}

	// The sensors hang off the camera, whose device carries the version.
	dws, _ := buildDiscoveryPayload("openqiara", camera.Sensor{ID: 2, Type: "DWS"})
	if dws.Device.ViaDevice != cameraDeviceID() || cameraDevice().SWVersion != "1.2.3" {
		t.Errorf("via_device=%q sw_version=%q", dws.Device.ViaDevice, cameraDevice().SWVersion)
	}

	// Entities are named by what they are: HA prepends the device name.
	for _, s := range []camera.Sensor{{ID: 2, Type: "DWS", Label: "Porte"}, {ID: 29, Type: "SRN", Label: "Sirène"}} {
		for _, e := range buildExtraDiscoveryTopics("openqiara", s) {
			if n := e.Payload.Name; n != "Batterie" && n != "Température" && n != "Pile faible" {
				t.Errorf("extra %s named %q", e.Topic, n)
			}
		}
	}
}

// The temperature entity is created with the sensor's first reading, before
// the state that feeds it, and rediscovered on reconnect even though the
// sensor list taken at the start knows no temperature.
func TestTemperatureEntityCreatedAtFirstReading(t *testing.T) {
	p, c := newRecordingPublisher()
	p.prefix = "openqiara"
	s := camera.Sensor{ID: 20, Type: "PIR"}
	tempTopic := "homeassistant/sensor/openqiara_20_temperature/config"
	has := func(topic string) bool {
		for _, m := range c.published {
			if m.topic == topic {
				return true
			}
		}
		return false
	}

	_ = p.PublishState(context.Background(), s)
	if has(tempTopic) {
		t.Fatal("temperature entity created without a reading")
	}

	s.Temperature = new(21)
	_ = p.PublishState(context.Background(), s)
	if n := len(c.published); n != 3 || c.published[1].topic != tempTopic {
		t.Fatalf("want entity then state, got %+v", c.published)
	}
	_ = p.PublishState(context.Background(), s) // already known: no new discovery

	c.published = nil
	p.resendAll()
	for p.sendNext() == nil {
	}
	if !has(tempTopic) {
		t.Error("temperature entity not rediscovered on reconnect")
	}
}

// battery_low is published for a siren that reported a level, never for the
// other sensors, nor for a siren not heard yet (#99).
func TestMarshalState_BatteryLow(t *testing.T) {
	low := true
	for _, tc := range []struct {
		name string
		s    camera.Sensor
		want any // nil: absent
	}{
		{"siren low", camera.Sensor{Type: "SRN", Battery: 13, BatteryLow: &low}, true},
		{"siren unknown", camera.Sensor{Type: "SRN"}, nil},
		{"door", camera.Sensor{Type: "DWS", Battery: 100}, nil},
		{"keypad", camera.Sensor{Type: "KPD", Battery: 100}, nil},
	} {
		data, err := marshalState(tc.s)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if v, ok := got["battery_low"]; (tc.want == nil && ok) || (tc.want != nil && v != tc.want) {
			t.Errorf("%s: payload %s, want battery_low %v", tc.name, data, tc.want)
		}
	}
}

// A removed sensor takes its low battery entity along.
func TestRemoveDiscoveryClearsBatteryLow(t *testing.T) {
	p, c := newRecordingPublisher()
	p.prefix = "openqiara"
	if err := p.RemoveDiscovery(context.Background(), 29); err != nil {
		t.Fatal(err)
	}
	for _, m := range c.published {
		if m.topic == "homeassistant/binary_sensor/openqiara_29_battery_low/config" {
			return
		}
	}
	t.Errorf("low battery entity not cleared: %+v", c.published)
}

// With a camera id, every id of ours in Home Assistant carries it, so that
// two cameras on one broker do not collide; without, they are unchanged
// (#94).
func TestCameraIDNamespacesIDs(t *testing.T) {
	SetCameraID("garage")
	t.Cleanup(func() { SetCameraID("") })

	srn := camera.Sensor{ID: 29, Type: "SRN", Temperature: new(20)}
	topic, _ := buildDiscoveryTopic(srn)
	p, _ := buildDiscoveryPayload("openqiara_garage", srn)
	extras := buildExtraDiscoveryTopics("openqiara_garage", srn)
	shutterTopic, shutterRaw := ShutterDiscoveryPayload("openqiara_garage")
	ivTopic, ivRaw := IVDetectionDiscoveryPayload("openqiara_garage", "human")
	updateTopic, update := updateDiscovery("openqiara_garage")
	var shutter, iv discoveryPayload
	if err := json.Unmarshal(shutterRaw, &shutter); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(ivRaw, &iv); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, got, want string }{
		{"siren topic", topic, "homeassistant/siren/openqiara_garage_29/config"},
		{"siren unique_id", p.UniqueID, "openqiara_garage_srn_29"},
		{"siren device", p.Device.Identifiers[0], "openqiara_garage_29"},
		{"siren via", p.Device.ViaDevice, "openqiara_garage_camera"},
		{"siren name", p.Device.Name, "OpenQiara SRN 29 (garage)"},
		{"battery topic", extras[0].Topic, "homeassistant/sensor/openqiara_garage_29_battery/config"},
		{"battery unique_id", extras[0].Payload.UniqueID, "openqiara_garage_srn_29_battery"},
		{"low battery topic", extras[1].Topic, "homeassistant/binary_sensor/openqiara_garage_29_battery_low/config"},
		{"low battery unique_id", extras[1].Payload.UniqueID, "openqiara_garage_srn_29_battery_low"},
		{"temperature topic", extras[2].Topic, "homeassistant/sensor/openqiara_garage_29_temperature/config"},
		{"temperature unique_id", extras[2].Payload.UniqueID, "openqiara_garage_srn_29_temperature"},
		{"shutter topic", shutterTopic, "homeassistant/switch/openqiara_garage_shutter/config"},
		{"shutter unique_id", shutter.UniqueID, "openqiara_garage_shutter"},
		{"shutter name", shutter.Name, "OpenQiara Shutter (garage)"},
		{"camera device", shutter.Device.Identifiers[0], "openqiara_garage_camera"},
		{"camera name", shutter.Device.Name, "OpenQiara Caméra (garage)"},
		{"iv topic", ivTopic, "homeassistant/binary_sensor/openqiara_garage_iv_human/config"},
		{"iv unique_id", iv.UniqueID, "openqiara_garage_iv_human"},
		{"update topic", updateTopic, "homeassistant/update/openqiara_garage_camera_update/config"},
		{"update unique_id", update.UniqueID, "openqiara_garage_camera_update"},
		{"alarm topic", alarmTopic(14), "homeassistant/alarm_control_panel/openqiara_garage_14/config"},
		{"alarm topic, no keypad", alarmTopic(0), "homeassistant/alarm_control_panel/openqiara_garage_alarm/config"},
		{"mqtt client", clientID(), "openqiara_garage"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	// Removing a sensor or the alarm clears the camera's own entities.
	pub, c := newRecordingPublisher()
	pub.prefix = "openqiara_garage"
	_ = pub.RemoveDiscovery(context.Background(), 29)
	_ = pub.RemoveAlarmDiscovery(context.Background(), 14)
	for _, m := range c.published {
		if strings.HasPrefix(m.topic, "homeassistant/") && !strings.Contains(m.topic, "/openqiara_garage_") {
			t.Errorf("removal cleared %s, not this camera's", m.topic)
		}
	}

	pub, c = newRecordingPublisher()
	_ = pub.PublishAlarmDiscovery(context.Background(), 14)
	var alarm alarmDiscoveryPayload
	if err := json.Unmarshal([]byte(c.published[0].payload), &alarm); err != nil {
		t.Fatal(err)
	}
	if alarm.UniqueID != "openqiara_garage_alarm" || alarm.Device.Identifiers[0] != "openqiara_garage_alarm" || alarm.Name != "OpenQiara Alarm (garage)" {
		t.Errorf("alarm: %q, %q, %q, want the camera's", alarm.UniqueID, alarm.Device.Identifiers[0], alarm.Name)
	}

	SetCameraID("")
	if p, _ := buildDiscoveryPayload("openqiara", srn); p.UniqueID != "openqiara_srn_29" || p.Device.ViaDevice != "openqiara_camera" || p.Device.Name != "OpenQiara SRN 29" || clientID() != "openqiara" {
		t.Errorf("without camera id: %q, %q, %q, client %q, want the single camera's", p.UniqueID, p.Device.ViaDevice, p.Device.Name, clientID())
	}
}

func TestTopicPrefix(t *testing.T) {
	for _, tc := range []struct{ prefix, id, want string }{
		{"", "", "openqiara"},
		{"openqiara", "", "openqiara"},
		{"", "garage", "openqiara_garage"},
		{"openqiara", "garage", "openqiara_garage"},
		{"maison", "garage", "maison"},
	} {
		if got := TopicPrefix(tc.prefix, tc.id); got != tc.want {
			t.Errorf("TopicPrefix(%q, %q) = %q, want %q", tc.prefix, tc.id, got, tc.want)
		}
	}
}
