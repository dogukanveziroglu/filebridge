//go:build !unix

package volume

import "io/fs"

func isOfOthers(fs.FileInfo) bool { return false }

func isOtherDisk(string, fs.FileInfo) bool { return false }
