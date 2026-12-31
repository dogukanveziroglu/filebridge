//go:build !darwin

package nfsfront

import "time"

// booted is when this computer was started. This front is only for macOS, but its tests run everywhere.
func booted() time.Time { return time.Unix(0, 0) }

func thesePrograms() programs { return nobodyKnows{} }

// nobodyKnows stands for the programs of a system that this front does not know.
type nobodyKnows struct{}

func (nobodyKnows) writers(map[uint64]bool, time.Duration) (map[uint64][]writer, bool) {
	return nil, true
}
func (nobodyKnows) writes(writer, uint64) bool   { return false }
func (nobodyKnows) maps(int, uint64) bool        { return false }
func (nobodyKnows) isThere(int) bool             { return true }
func (nobodyKnows) isEnding(int) bool            { return false }
func (nobodyKnows) hidden() time.Time            { return time.Time{} }
func (nobodyKnows) meets()                       {}
func (nobodyKnows) isMet(int) bool               { return true }
func (nobodyKnows) hears(func(int, bool)) func() { return func() {} }
