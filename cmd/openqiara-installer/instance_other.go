//go:build !windows

package main

// singleInstance: only Windows needs it, see cards_windows.go.
func singleInstance() bool { return true }
