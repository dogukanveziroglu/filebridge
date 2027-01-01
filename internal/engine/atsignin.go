package engine

import (
	"context"
	"errors"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/autostart"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// atSignIn implements api.AtSignIn for the engine that runs.
type atSignIn struct {
	engine autostart.Engine
	mu     sync.Mutex // one change after the other
}

func (a *atSignIn) Get(ctx context.Context) (wire.AtSignIn, error) {
	s, err := autostart.Look(ctx, a.engine)
	if err != nil {
		return wire.AtSignIn{}, wire.Errorf(wire.CodeNotSupported, "nobody can say whether filebridge starts when you sign in: %w", err)
	}
	return AtSignIn(s), nil
}

func (a *atSignIn) Set(ctx context.Context, on bool) (wire.AtSignIn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change := autostart.Off
	if on {
		change = autostart.On
	}
	if err := change(ctx, a.engine); err != nil {
		code := wire.CodeNotSupported
		if _, isOthers := errors.AsType[*autostart.NotOursError](err); isOthers {
			code = wire.CodeChanged
		}
		return wire.AtSignIn{}, wire.Errorf(code, "this was not changed: %w", err)
	}
	return a.Get(ctx)
}

// AtSignIn is the form in which clients get it.
func AtSignIn(s autostart.State) wire.AtSignIn {
	return wire.AtSignIn{On: s.On, File: s.File, Program: s.Program, Problem: s.Problem, CanRepair: s.CanRepair, Notes: append([]string{}, s.Notes...)}
}
