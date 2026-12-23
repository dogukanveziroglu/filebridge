package engine

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/catalog"
	"github.com/dogukanveziroglu/filebridge/internal/store"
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

// withoutSecrets returns the options that clients may see, which are those that hold no
// secret.
func withoutSecrets(c store.Connection) map[string]string {
	one := store.NewMemory()
	if err := one.Add(c); err != nil {
		return nil
	}
	view, err := connection.New(one, nil, catalog.Catalog{}).Get(c.ID)
	if err != nil {
		return nil
	}
	options := make(map[string]string, len(view.Options))
	for name, option := range view.Options {
		if option.Value != "" {
			options[name] = option.Value
		}
	}
	return options
}

func (c *realCore) Warnings() []string { return c.runtime.Warnings() }

func (c *realCore) Close(ctx context.Context) error { return c.runtime.Close(ctx) }
