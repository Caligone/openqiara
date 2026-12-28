//go:build !darwin && !windows && !linux

package main

import (
	"errors"
	"os"
)

// Card readers are listed on macOS, Windows and Linux only.
func systemCards(bool) ([]card, error) { return nil, nil }

// ejectCard: the card is pulled out by hand, for now.
func ejectCard(card) error { return errors.New("not ejected") }

// openCard opens the card's device for reading and writing.
func openCard(c card) (*os.File, error) { return os.OpenFile(c.path, os.O_RDWR, 0) }
