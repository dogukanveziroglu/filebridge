//go:build !unix

package spool

import "os"

func isOwn(os.FileInfo) bool { return true }
