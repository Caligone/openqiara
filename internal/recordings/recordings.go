// Package recordings deals with the videos the vendor's app recorded on the
// card. Its cloud is gone: nothing reads them any more, and nothing deletes
// them.
package recordings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Card is the recordings of this camera.
var Card = &Folder{Path: "/media/720p"}

// Folder is where recordings are.
type Folder struct {
	Path string

	mu       sync.Mutex
	measured bool
	sizeMB   int
}

// SizeMB is what the recordings weigh, 0 if there are none. Measured once,
// thousands of files being slow to go through: the vendor's recorder, which
// starts with the camera, is stopped at once.
func (f *Folder) SizeMB() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.measured {
		f.measure()
	}
	return f.sizeMB
}

func (f *Folder) measure() {
	var size int64
	err := filepath.WalkDir(f.Path, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == f.Path && !errors.Is(err, fs.ErrNotExist) {
				return err // measured again the next time
			}
			return nil // what cannot be read does not count
		}
		if i, err := d.Info(); err == nil && i.Mode().IsRegular() {
			size += i.Size()
		}
		return nil
	})
	f.sizeMB, f.measured = int(size/1_000_000), err == nil
}

// Erase deletes the recordings, for good, and keeps their folder.
func (f *Folder) Erase() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer f.measure()
	i, err := os.Lstat(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !i.IsDir() { // a link would take us elsewhere
		return fmt.Errorf("%s is not a folder", f.Path)
	}
	entries, err := os.ReadDir(f.Path)
	errs := []error{err}
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(f.Path, e.Name())))
	}
	return errors.Join(errs...)
}
