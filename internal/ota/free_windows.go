package ota

import "golang.org/x/sys/windows"

// freeBytes: only the installer builds this package for Windows, to find
// the latest release; it never installs there.
func freeBytes(path string) (uint64, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(p, &free, nil, nil)
	return free, err
}
