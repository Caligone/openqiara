package camera

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadUpsideDown reads the settings as hlcamd writes them.
func TestReadUpsideDown(t *testing.T) {
	for name, tc := range map[string]struct {
		file    string
		want    bool
		wantErr bool
	}{
		"normal":          {file: `{"parameters":{"config.video.rotation.mode":{"def":0,"max":3,"min":0,"type":"uint32","val":0}},"ts":1797354472}`},
		"upside down":     {file: `{"parameters":{"config.video.rotation.mode":{"def":0,"max":3,"min":0,"type":"uint32","val":2}},"ts":1797354472}`, want: true},
		"other settings":  {file: `{"parameters":{"config.motion-detection.ignore-grid":{"height":72,"type":"vec<uint32>","val":[],"width":96}}}`},
		"not JSON":        {file: `{"parameters":`, wantErr: true},
		"no file written": {},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hlcamd-parameters.json")
			if tc.file != "" {
				if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readUpsideDown(path)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("readUpsideDown = %v, %v, want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
