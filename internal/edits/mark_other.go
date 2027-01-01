//go:build !darwin && !windows

package edits

// marksAsForeign is for systems that warn before they open a file from the network.
func marksAsForeign(string) {}
