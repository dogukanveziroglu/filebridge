// Package share makes links with which others can open a file, at each service in its own way. So far that is S3. See
// docs/design/services.md.
package share

import (
	"context"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Links implements links.Servers.
type Links struct{ runtime *rcl.Runtime }

// New returns the links of all connections that a runtime can open.
func New(r *rcl.Runtime) *Links { return &Links{r} }

// Offer implements links.Servers.
func (l *Links) Offer(ctx context.Context, at wire.Location, kind wire.EntryKind) (wire.LinkOffer, error) {
	var offer wire.LinkOffer
	err := l.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		offer, err = offerS3(ctx, b, at.Path, kind)
		return err
	})
	if err != nil {
		return wire.LinkOffer{}, err // the function may still be running
	}
	return offer, nil
}

// Make implements links.Servers.
func (l *Links) Make(ctx context.Context, at wire.Location, n wire.NewLink) (wire.SharedLink, error) {
	var made wire.SharedLink
	err := l.runtime.UseSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) (err error) {
		made, err = makeS3(ctx, b, at.Path, *n.Ends)
		return err
	})
	if err != nil {
		return wire.SharedLink{}, err // as in Offer
	}
	return made, nil
}

func refused(format string, args ...any) wire.LinkOffer {
	why := wire.Errorf(wire.CodeNotSupported, format, args...)
	return wire.LinkOffer{Refused: &wire.ErrorPayload{Code: why.Code, Message: why.Message}, Opens: []string{}}
}
