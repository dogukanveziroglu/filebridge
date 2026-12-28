//go:build !unix

package imports

import "io/fs"

// othersCanChange always says no: on Windows, the folder of a user is closed to all others.
func othersCanChange(fs.FileInfo) (foreign bool, who string) { return false, "" }
