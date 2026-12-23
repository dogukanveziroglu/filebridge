//go:build !linux && !darwin && !windows

package rcl

import "errors"

func renameNoReplace(_, _ string) error { return errors.ErrUnsupported }
