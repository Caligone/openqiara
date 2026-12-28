package camera

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// highBitrateFile asks for the higher video bitrate, by being there: hlcamd
// takes its 1080p bitrate only when it starts, so boot.sh reads it (#124).
// Its live_bitrate property sets the 720p encoder, which is off.
const highBitrateFile = "/data/video_high_bitrate"

// SetHighBitrate chooses the video bitrate from the next boot on: 4 Mbit/s,
// or hlcamd's own 1 Mbit/s.
func (c *RadioClient) SetHighBitrate(on bool) error {
	return setFlag(highBitrateFile, on)
}

// HighBitrate tells which bitrate was chosen, applied yet or not.
func (c *RadioClient) HighBitrate() (bool, error) {
	return readFlag(highBitrateFile)
}

func setFlag(path string, on bool) error {
	var err error
	if on {
		err = os.WriteFile(path, nil, 0o644)
	} else if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("camera: video bitrate: %w", err)
	}
	return nil
}

func readFlag(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("camera: video bitrate: %w", err)
	}
	return true, nil
}
