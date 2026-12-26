package camera

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
)

// Picture holds hlcamd's picture settings: when it switches to night
// (infrared), its daytime settings, each from 0 to 100, and its night
// settings, which are exposure limits in hlcamd's own units.
type Picture struct {
	DayNight   string `json:"day_night"` // DayNightAuto, DayNightDay or DayNightNight
	Brightness int    `json:"brightness"`
	Contrast   int    `json:"contrast"`
	Lightness  int    `json:"lightness"`
	Saturation int    `json:"saturation"`
	// Night limits: the longest exposure in microseconds, and the most
	// gain the sensor and the image processor may add.
	NightMaxShutterUS  int `json:"night_max_shutter_us"`
	NightMaxSensorGain int `json:"night_max_sensor_gain"`
	NightMaxISPGain    int `json:"night_max_isp_gain"`
}

// Values of Picture.DayNight.
const (
	DayNightAuto  = "auto"  // hlcamd switches on the light it sees
	DayNightDay   = "day"   // always in colour, never infrared
	DayNightNight = "night" // always infrared
)

// dayNightModes maps Picture.DayNight to hlcamd's config.sensor.night_day_mode.
var dayNightModes = map[string]int{DayNightNight: 0, DayNightAuto: 1, DayNightDay: 2}

// DefaultPicture is hlcamd's own default, used until a setting is saved.
var DefaultPicture = Picture{
	DayNight: DayNightAuto, Brightness: 75, Contrast: 50, Lightness: 55, Saturation: 75,
	NightMaxShutterUS: 14000, NightMaxSensorGain: 8192000, NightMaxISPGain: 16383,
}

// SetPicture applies the picture settings. hlcamd applies them at once, to
// every stream, and saves them itself.
func (c *RadioClient) SetPicture(ctx context.Context, p Picture) error {
	mode, ok := dayNightModes[p.DayNight]
	if !ok {
		return fmt.Errorf("camera: unknown day/night mode %q", p.DayNight)
	}
	settings := fmt.Sprintf(`{"parameters":{`+
		`"config.sensor.night_day_mode":{"val":%d},`+
		`"config.sensor.day.brightness":{"val":%d},"config.sensor.day.contrast":{"val":%d},`+
		`"config.sensor.day.lightness":{"val":%d},"config.sensor.day.saturation":{"val":%d},`+
		`"config.sensor.night.MaxShutterUS":{"val":%d},"config.sensor.night.MaxSensorGain":{"val":%d},`+
		`"config.sensor.night.MaxISPGain":{"val":%d}}}`,
		mode, p.Brightness, p.Contrast, p.Lightness, p.Saturation,
		p.NightMaxShutterUS, p.NightMaxSensorGain, p.NightMaxISPGain)
	if out, err := exec.CommandContext(ctx, "fbxbusctl", "set", "hlcamd", "video_settings", settings).CombinedOutput(); err != nil {
		return fmt.Errorf("camera: hlcamd picture: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Picture reads the picture settings back.
func (c *RadioClient) Picture() (Picture, error) {
	return readPicture(hlcamdParameters)
}

// readPicture reads the picture settings from hlcamd's settings file. A
// setting not in the file has its hlcamd default.
func readPicture(path string) (Picture, error) {
	p := DefaultPicture
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("camera: hlcamd settings: %w", err)
	}
	// A field each: other settings hold other types (the motion grid is
	// a list).
	type setting struct {
		Val *int `json:"val"`
	}
	var f struct {
		Parameters struct {
			DayNight   setting `json:"config.sensor.night_day_mode"`
			Brightness setting `json:"config.sensor.day.brightness"`
			Contrast   setting `json:"config.sensor.day.contrast"`
			Lightness  setting `json:"config.sensor.day.lightness"`
			Saturation setting `json:"config.sensor.day.saturation"`
			Shutter    setting `json:"config.sensor.night.MaxShutterUS"`
			SensorGain setting `json:"config.sensor.night.MaxSensorGain"`
			ISPGain    setting `json:"config.sensor.night.MaxISPGain"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return p, fmt.Errorf("camera: hlcamd settings: %w", err)
	}
	if v := f.Parameters.DayNight.Val; v != nil {
		for name, mode := range dayNightModes {
			if mode == *v {
				p.DayNight = name
			}
		}
	}
	for _, s := range []struct {
		dst *int
		v   setting
	}{
		{&p.Brightness, f.Parameters.Brightness}, {&p.Contrast, f.Parameters.Contrast},
		{&p.Lightness, f.Parameters.Lightness}, {&p.Saturation, f.Parameters.Saturation},
		{&p.NightMaxShutterUS, f.Parameters.Shutter}, {&p.NightMaxSensorGain, f.Parameters.SensorGain},
		{&p.NightMaxISPGain, f.Parameters.ISPGain},
	} {
		if s.v.Val != nil {
			*s.dst = *s.v.Val
		}
	}
	return p, nil
}
