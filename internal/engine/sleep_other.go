//go:build !linux && !darwin && !windows

package engine

import (
	"context"
	"errors"
)

func connectLogin(context.Context) (loginManager, error) { return nil, errors.ErrUnsupported }
