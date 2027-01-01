//go:build !linux && !darwin && !windows

package tray

import "context"

var noPlace = &NoPlaceError{Text: "filebridge has no icon for this system. Everything else works."}

// NewIcon makes the icon of this system.
func NewIcon(Options) (Icon, error) { return nil, noPlace }

// CanShow returns a NoPlaceError if nobody could see the icon here.
func CanShow(context.Context) error { return noPlace }
