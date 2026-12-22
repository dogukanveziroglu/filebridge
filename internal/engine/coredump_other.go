//go:build !unix

package engine

func disableCoreDumps() error { return nil }
