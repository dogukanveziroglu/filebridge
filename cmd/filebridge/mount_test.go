package main

import (
	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeVolumes are the volumes of fakeEngine. No command asks for them yet.
type fakeVolumes struct {
	api.Volumes // a call that no test expects hits the nil interface
}

func (*fakeVolumes) Subscribe(func(wire.Volume), func(string)) {}
