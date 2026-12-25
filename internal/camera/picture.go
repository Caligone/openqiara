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

// Picture holds hlcamd's daytime picture settings, each from 0 to 100.
// hlcamd ignores them at night (infrared): its night settings are exposure
// limits, not exposed yet.
type Picture struct {
	Brightness int `json:"brightness"`
	Contrast   int `json:"contrast"`
	Lightness  int `json:"lightness"`
	Saturation int `json:"saturation"`
}

// DefaultPicture is hlcamd's own default, used until a setting is saved.
var DefaultPicture = Picture{Brightness: 75, Contrast: 50, Lightness: 55, Saturation: 75}

// hlcamd's names for the Picture fields.
const (
	keyBrightness = "config.sensor.day.brightness"
	keyContrast   = "config.sensor.day.contrast"
	keyLightness  = "config.sensor.day.lightness"
	keySaturation = "config.sensor.day.saturation"
)

// SetPicture applies the daytime picture settings. hlcamd applies them at
// once, to every stream, and saves them itself.
func (c *RadioClient) SetPicture(ctx context.Context, p Picture) error {
	settings := fmt.Sprintf(`{"parameters":{%q:{"val":%d},%q:{"val":%d},%q:{"val":%d},%q:{"val":%d}}}`,
		keyBrightness, p.Brightness, keyContrast, p.Contrast,
		keyLightness, p.Lightness, keySaturation, p.Saturation)
	if out, err := exec.CommandContext(ctx, "fbxbusctl", "set", "hlcamd", "video_settings", settings).CombinedOutput(); err != nil {
		return fmt.Errorf("camera: hlcamd picture: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Picture reads the daytime picture settings back.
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
			Brightness setting `json:"config.sensor.day.brightness"`
			Contrast   setting `json:"config.sensor.day.contrast"`
			Lightness  setting `json:"config.sensor.day.lightness"`
			Saturation setting `json:"config.sensor.day.saturation"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return p, fmt.Errorf("camera: hlcamd settings: %w", err)
	}
	for _, s := range []struct {
		dst *int
		v   setting
	}{
		{&p.Brightness, f.Parameters.Brightness}, {&p.Contrast, f.Parameters.Contrast},
		{&p.Lightness, f.Parameters.Lightness}, {&p.Saturation, f.Parameters.Saturation},
	} {
		if s.v.Val != nil {
			*s.dst = *s.v.Val
		}
	}
	return p, nil
}
