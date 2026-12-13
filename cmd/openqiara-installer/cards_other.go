//go:build !darwin

package main

import "os"

// Card readers are listed on macOS only, for now (#95).
func systemCards(bool) ([]card, error) { return nil, nil }

// openCard opens the card's device for reading and writing.
func openCard(c card) (*os.File, error) { return os.OpenFile(c.path, os.O_RDWR, 0) }
