package engine

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
)

// realCore joins the packages behind the API.
type realCore struct {
	catalog.Catalog
	*connection.Service
	runtime *rcl.Runtime
}

func startCore(cfg rcl.Config) (core, error) {
	r, err := rcl.Start(cfg)
	if err != nil {
		return nil, err
	}
	return &realCore{
		Service: connection.New(cfg.Store, r, catalog.Catalog{}),
		runtime: r,
	}, nil
}

func (c *realCore) Warnings() []string { return c.runtime.Warnings() }

func (c *realCore) Close(ctx context.Context) error { return c.runtime.Close(ctx) }
