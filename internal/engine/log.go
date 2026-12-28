package engine

import (
	"context"
	"log/slog"
	"strings"
)

// rcloneNotice is the level with which rclone begins what a user should see. One below it, every
// copied file has a line of its own.
const rcloneNotice = slog.Level(2)

// calmer is the log for rclone. It passes on what is important, or everything if the log is for
// debugging.
type calmer struct{ slog.Handler }

func (c calmer) debugs(ctx context.Context) bool { return c.Handler.Enabled(ctx, slog.LevelDebug) }

// Enabled implements slog.Handler.
func (c calmer) Enabled(ctx context.Context, level slog.Level) bool {
	return c.debugs(ctx) || level >= rcloneNotice && c.Handler.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (c calmer) Handle(ctx context.Context, rec slog.Record) error {
	// Each symbolic link in a folder gives such a line. It advises an option that filebridge does
	// not have, and the listing has the link anyway.
	if !c.debugs(ctx) && strings.Contains(rec.Message, "--copy-links") {
		return nil
	}
	// Somebody has paused or cancelled a transfer, or the engine ends. That is no error of a file. Whoever ends a call for another
	// reason says it.
	if !c.debugs(ctx) && strings.HasSuffix(rec.Message, ": "+context.Canceled.Error()) {
		return nil
	}
	return c.Handler.Handle(ctx, rec)
}

// WithAttrs implements slog.Handler.
func (c calmer) WithAttrs(attrs []slog.Attr) slog.Handler { return calmer{c.Handler.WithAttrs(attrs)} }

// WithGroup implements slog.Handler.
func (c calmer) WithGroup(name string) slog.Handler { return calmer{c.Handler.WithGroup(name)} }
