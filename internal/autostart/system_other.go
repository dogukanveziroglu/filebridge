//go:build !linux && !darwin && !windows

package autostart

import (
	"context"
	"errors"
)

func (c *computer) system() {
	c.ways = func(context.Context) ([]way, error) {
		return nil, errors.New("filebridge does not know how this system starts programs when somebody signs in")
	}
}
