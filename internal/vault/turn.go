package vault

import "context"

// turn is held during a call into the vault of the system.
var turn = make(chan struct{}, 1)

// inTurn runs call and waits for it as long as ctx allows. A call cannot be ended while the
// system asks the user for a password. The next one then waits for its turn, so that there is
// never more than one question on the screen.
func inTurn(ctx context.Context, call func() ([]byte, error)) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type result struct {
		text []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-turn }()
		text, err := call()
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
