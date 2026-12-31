//go:build !linux && !darwin && !windows

package main

import "errors"

func hideTyping(int) (restore func(), err error) { return nil, errors.ErrUnsupported }
