package redact

import (
	"context"
	"fmt"
	"log/slog"
)

// Handler wraps a log handler so that messages and attributes are filtered.
//
// Attributes bound with Logger.With are filtered when they are bound, so a secret
// has to be registered before a logger carries it.
func (r *Redactor) Handler(next slog.Handler) slog.Handler {
	return handler{redactor: r, next: next}
}

type handler struct {
	redactor *Redactor
	next     slog.Handler
}

func (h handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h handler) Handle(ctx context.Context, rec slog.Record) error {
	clean := slog.NewRecord(rec.Time, rec.Level, h.redactor.String(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(h.redactor.attr(a))
		return true
	})
	return h.next.Handle(ctx, clean)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return handler{h.redactor, h.next.WithAttrs(h.redactor.attrs(attrs))}
}

func (h handler) WithGroup(name string) slog.Handler {
	return handler{h.redactor, h.next.WithGroup(name)}
}

func (r *Redactor) attrs(list []slog.Attr) []slog.Attr {
	clean := make([]slog.Attr, len(list))
	for i, a := range list {
		clean[i] = r.attr(a)
	}
	return clean
}

func (r *Redactor) attr(a slog.Attr) slog.Attr {
	a.Key = r.String(a.Key)
	a.Value = a.Value.Resolve()
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(r.String(a.Value.String()))
	case slog.KindGroup:
		a.Value = slog.GroupValue(r.attrs(a.Value.Group())...)
	case slog.KindAny:
		// Errors, structs and the like. The next handler could print a value in
		// another way than the one checked here, so it only gets the checked text.
		switch v := a.Value.Any().(type) {
		case nil: // also an empty Attr, which handlers must leave out
		case []byte:
			a.Value = slog.StringValue(r.String(string(v)))
		default:
			a.Value = slog.StringValue(r.String(fmt.Sprint(v)))
		}
	}
	return a
}
