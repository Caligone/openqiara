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

// hlcamdParameters is where hlcamd keeps its video settings.
const hlcamdParameters = "/data/hlcamd-parameters.json"

// Values of hlcamd's config.video.rotation.mode. It also takes 1 (90°) and
// 3 (270°), but then stretches the picture to 16:9.
const (
	rotationNone = 0
	rotation180  = 2
)

// SetUpsideDown turns the picture by 180°, for a camera mounted upside
// down. hlcamd applies it at once, to every stream, and saves it itself.
func (c *RadioClient) SetUpsideDown(ctx context.Context, on bool) error {
	mode := rotationNone
	if on {
		mode = rotation180
	}
	settings := fmt.Sprintf(`{"parameters":{"config.video.rotation.mode":{"val":%d}}}`, mode)
	if out, err := exec.CommandContext(ctx, "fbxbusctl", "set", "hlcamd", "video_settings", settings).CombinedOutput(); err != nil {
		return fmt.Errorf("camera: hlcamd rotation: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UpsideDown tells whether the picture is turned by 180°.
func (c *RadioClient) UpsideDown() (bool, error) {
	return readUpsideDown(hlcamdParameters)
}

// readUpsideDown reads the rotation from hlcamd's settings file. hlcamd
// without a file, or without this setting in it, does not turn the picture.
func readUpsideDown(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("camera: hlcamd settings: %w", err)
	}
	var f struct {
		Parameters struct {
			Rotation struct {
				Val int `json:"val"`
			} `json:"config.video.rotation.mode"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return false, fmt.Errorf("camera: hlcamd settings: %w", err)
	}
	return f.Parameters.Rotation.Val == rotation180, nil
}
