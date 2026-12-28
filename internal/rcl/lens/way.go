package lens

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Outside returns the folder in the next encrypted one around a place, or else at its server. Whoever reads the files without filebridge has
// to begin there. For the root of a combine there is none, and the error is bad_request.
func (t *Table) Outside(ctx context.Context, at wire.Location) (wire.Location, error) {
	w, err := t.follow(ctx, at, wire.Folder)
	if err != nil {
		return wire.Location{}, err
	}
	if w.end.Parts != nil {
		return wire.Location{}, wire.Errorf(wire.CodeBadRequest, "this is no folder of a server, but several side by side; choose one of them")
	}
	for _, s := range w.steps {
		if s.isSealed {
			return s.at, nil
		}
	}
	return w.steps[len(w.steps)-1].at, nil
}
