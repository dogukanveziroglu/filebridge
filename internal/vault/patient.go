package vault

import (
	"context"
	"sync"
	"time"
)

// A Looker is a Source that can say whether it is open, so that it would not ask the user for a password now. It asks nobody and starts nothing.
type Looker interface {
	IsOpen(ctx context.Context) bool
}

// lookAgain is how often a vault is looked at that is about to open. Tests change it.
var lookAgain = 200 * time.Millisecond

// Patient returns a Source for an engine that starts together with the session of the user. The sign-in opens the vault a moment later, with the
// password that the user has just typed in. Whoever asks before that puts a question for the same password on the screen. So the first use waits
// for that, as long as limit at most.
func Patient(source Source, limit time.Duration) Source {
	looker, ok := source.(Looker)
	if !ok {
		return source
	}
	return &patient{Source: source, looker: looker, limit: limit}
}

type patient struct {
	Source
	looker Looker
	limit  time.Duration
	once   sync.Once
}

func (p *patient) wait(ctx context.Context) {
	p.once.Do(func() {
		ctx, cancel := context.WithTimeout(ctx, p.limit)
		defer cancel()
		for !p.looker.IsOpen(ctx) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(lookAgain):
			}
		}
	})
}

// IsOpen implements Looker.
func (p *patient) IsOpen(ctx context.Context) bool { return p.looker.IsOpen(ctx) }

// Get implements Source.
func (p *patient) Get(ctx context.Context, name string) ([]byte, error) {
	p.wait(ctx)
	return p.Source.Get(ctx, name)
}

// Put implements Source.
func (p *patient) Put(ctx context.Context, name string, key []byte) error {
	p.wait(ctx)
	return p.Source.Put(ctx, name, key)
}
