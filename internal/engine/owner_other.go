//go:build !unix

package engine

func isOfOthers(string) bool { return false }
