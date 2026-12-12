//go:build !darwin

package main

// Card readers are listed on macOS only, for now (#95).
func systemCards(bool) ([]card, error) { return nil, nil }

func grantAccess(card) error { return nil }
