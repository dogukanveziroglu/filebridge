//go:build !linux && !darwin

package engine

import (
	"context"
	"errors"
)

func connectLogin(context.Context) (loginManager, error) { return nil, errors.ErrUnsupported }
