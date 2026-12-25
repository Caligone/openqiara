package camera

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadPicture reads the settings as hlcamd writes them.
func TestReadPicture(t *testing.T) {
	for name, tc := range map[string]struct {
		file    string
		want    Picture
		wantErr bool
	}{
		"saved": {
			file: `{"parameters":{"config.motion-detection.ignore-grid":{"height":72,"type":"vec<uint32>","val":[],"width":96},` +
				`"config.sensor.day.brightness":{"def":75,"max":100,"min":0,"type":"uint32","val":50},` +
				`"config.sensor.day.contrast":{"def":50,"max":100,"min":0,"type":"uint32","val":0},` +
				`"config.sensor.day.lightness":{"def":55,"max":100,"min":0,"type":"uint32","val":55},` +
				`"config.sensor.day.saturation":{"def":75,"max":100,"min":0,"type":"uint32","val":100},` +
				`"config.sensor.night_day_mode":{"def":1,"max":2,"min":0,"type":"uint32","val":2}},"ts":1798195246}`,
			want: Picture{DayNight: DayNightDay, Brightness: 50, Contrast: 0, Lightness: 55, Saturation: 100},
		},
		"always night": {
			file: `{"parameters":{"config.sensor.night_day_mode":{"def":1,"max":2,"min":0,"type":"uint32","val":0}}}`,
			want: Picture{DayNight: DayNightNight, Brightness: 75, Contrast: 50, Lightness: 55, Saturation: 75},
		},
		"only rotation saved": {
			file: `{"parameters":{"config.video.rotation.mode":{"def":0,"max":3,"min":0,"type":"uint32","val":2}}}`,
			want: DefaultPicture,
		},
		"not JSON":        {file: `{"parameters":`, want: DefaultPicture, wantErr: true},
		"no file written": {want: DefaultPicture},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hlcamd-parameters.json")
			if tc.file != "" {
				if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readPicture(path)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("readPicture = %+v, %v, want %+v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
