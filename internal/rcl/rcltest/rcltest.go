// Package rcltest does for tests of other packages what only internal/rcl may ask rclone for.
package rcltest

import (
	"context"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"

	"github.com/rclone/rclone/fs/object"
)

// Put makes a file at a connection. That can be one in memory, with names that no disk here can have.
func Put(ctx context.Context, r *rcl.Runtime, connection, name, content string) error {
	return r.Use(ctx, []string{connection}, func(ctx context.Context, b []*rcl.Backend) error {
		_, err := b[0].Fs.Put(ctx, strings.NewReader(content), object.NewStaticObjectInfo(name, time.Now(), int64(len(content)), true, nil, nil))
		return err
	})
}
