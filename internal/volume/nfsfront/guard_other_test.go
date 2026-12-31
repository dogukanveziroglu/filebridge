//go:build !unix

package nfsfront

func isGuard() bool { return false }
