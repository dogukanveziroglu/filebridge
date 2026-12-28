package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// toEngine and toDisk change how names on this computer are written. The engine writes them
// as rclone does: a symbol stands for each control character, such as ␊ for a line break, and
// a quote sign (‛) comes before a real symbol, before a real ／ and before another quote sign.
// Without the change, a name with a line break could not be given, and one with a symbol would
// mean another file.
var toEngine, toDisk = rcl.PathFromDisk, rcl.PathToDisk

// isID is true for the ids that the engine makes.
var isID = regexp.MustCompile(`^c_[a-z2-7]{12}$`).MatchString

// idOf returns the id of the connection that somebody means with its id or with its whole name. If several have the name, nothing may
// happen to the wrong one.
func (a *app) idOf(ctx context.Context, name string) (string, error) {
	if name == wire.LocalID || isID(name) {
		return name, nil
	}
	var all []wire.Connection
	if _, err := a.call(ctx, http.MethodGet, "/v1/connections", nil, &all); err != nil {
		return "", err
	}
	var ids []string
	for _, c := range all {
		if c.ID == name {
			return name, nil
		}
		if !c.BuiltIn && norm.NFC.String(c.Label) == norm.NFC.String(name) {
			ids = append(ids, c.ID)
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], nil
	case len(ids) > 1:
		return "", usageError{fmt.Errorf("%d connections have the name %q; use the ID of the one that you mean: %s", len(ids), name, strings.Join(ids, ", "))}
	case strings.HasPrefix(name, "c_"):
		return name, nil // the engine says that there is none
	}
	return "", wire.Errorf(wire.CodeNotFound, "no connection has the ID or the name %q; to see all of them, use: %s", name, a.command("connections"))
}
