package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/dogukanveziroglu/filebridge/internal/address"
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

// saved returns all connections. One command can name many places, so it asks for them once.
func (a *app) saved(ctx context.Context) ([]wire.Connection, error) {
	if a.connections == nil {
		if _, err := a.call(ctx, http.MethodGet, "/v1/connections", nil, &a.connections); err != nil {
			return nil, err
		}
	}
	return a.connections, nil
}

func sameLabel(one, other string) bool { return norm.NFC.String(one) == norm.NFC.String(other) }

// idOf returns the id of the connection that somebody means with its id or with its whole name. If several have the name, nothing may
// happen to the wrong one.
func (a *app) idOf(ctx context.Context, name string) (string, error) {
	if name == wire.LocalID || isID(name) {
		return name, nil
	}
	if address.HasScheme(name) { // perhaps with a password in it
		return "", usageError{errors.New("this needs the ID or the name of a connection, and not an address; to see all of them, use: " + a.command("connections"))}
	}
	all, err := a.saved(ctx)
	if err != nil {
		return "", err
	}
	var ids []string
	for _, c := range all {
		if c.ID == name {
			return name, nil
		}
		if !c.BuiltIn && sameLabel(c.Label, name) {
			ids = append(ids, c.ID)
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], nil
	case len(ids) > 1:
		return "", usageError{fmt.Errorf("%d connections have the name %q; use the ID of the one that you mean: %s", len(ids), name, strings.Join(ids, ", "))}
	case strings.HasPrefix(name, "c_") && !strings.Contains(name, "/"):
		return name, nil // the engine says that there is none
	}
	// It is only named and not taken: two connections can differ in nothing else, and a command such as "rm" must not guess.
	perhaps := ""
	for _, c := range all {
		if !c.BuiltIn && strings.EqualFold(norm.NFC.String(c.Label), norm.NFC.String(name)) {
			perhaps = fmt.Sprintf("; perhaps you mean %q", c.Label)
		}
	}
	return "", wire.Errorf(wire.CodeNotFound, "no connection has the ID or the name %q%s; to see all of them, use: %s", name, perhaps, a.command("connections"))
}

// placesOf returns a function that writes a place as people do, with the name of its connection, such as NAS:backup. Each command takes that. Where the name is not
// the only one, or could be read as something else, it is the ID.
func (a *app) placesOf(ctx context.Context) func(at wire.Location) string {
	all, _ := a.saved(ctx) // the ids have to do then
	return func(at wire.Location) string {
		if at.Connection == wire.LocalID {
			return printPlace(at)
		}
		label, others := "", 0
		for _, c := range all {
			if c.ID == at.Connection {
				label = c.Label
			}
		}
		for _, c := range all {
			if c.ID != at.Connection && (sameLabel(c.Label, label) || c.ID == label) {
				others++
			}
		}
		isClear := utf8.RuneCountInString(label) > 1 && !strings.ContainsAny(label, `:/\`) && label == strings.TrimSpace(label) && label == escape(label) && label != wire.LocalID && !isID(label) && !strings.HasPrefix(label, "c_")
		if !isClear || others > 0 {
			return printPlace(at)
		}
		return label + ":" + at.Path
	}
}
