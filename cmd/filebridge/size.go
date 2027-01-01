package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/lens"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file has what the commands say about object stores, where a move is a copy of every file. See
// docs/design/objects.md.

// manyFiles and manyRequests are from how many on somebody is asked before a service copies files. A thing that is chosen by
// itself takes more requests than one in a folder.
const (
	manyFiles    = 1000
	manyRequests = 10_000
)

// fewThings is up to how many things the engine is asked about each of them. For more, the lists of their folders say what
// they are, but such a list can be long.
const fewThings = 10

// countingLimit is after how long the commands ask about nothing else. The engine itself needs up to ten seconds for one
// folder. Tests use less.
var countingLimit = 10 * time.Second

func yesFlag(c *cobra.Command, yes *bool) { c.Flags().BoolVar(yes, "yes", false, "do not ask") }

// takeAway makes a transfer that moves or deletes things, and asks before that if it means very many copies.
func (a *app) takeAway(ctx context.Context, n wire.NewTransfer, yes bool, wait waiting) error {
	// If the input is no terminal, it goes on, because nothing can be lost.
	if !yes && !a.json && term.IsTerminal(int(a.in.Fd())) {
		if err := a.askAboutCopies(ctx, n); err != nil {
			return err
		}
	}
	return a.transfer(ctx, n.Operation, "/v1/transfers", n, wait)
}

func (a *app) askAboutCopies(ctx context.Context, n wire.NewTransfer) error {
	c := &counting{app: a, stores: map[string]wire.Connection{}}
	done := make(chan error, 1)
	go func() { done <- c.count(ctx, n) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(time.Second):
		say(a.errOut, "Counting the files ...\n")
		err = <-done
	}
	if err != nil || c.things == 0 || c.complete && c.objects < manyFiles && c.requests < manyRequests {
		return err
	}
	it, has := "\""+c.name+"\"", "has"
	if c.things > 1 {
		it, has = count(int64(c.things), "thing", "things"), "have"
	}
	if c.unknown != nil && c.objects == 0 {
		say(a.errOut, "Nobody knows how much %s %s: %s.", it, has, strings.TrimSuffix(c.unknown.Message, "."))
	} else {
		least := ""
		if !c.complete {
			least = "at least "
		}
		say(a.errOut, "%s %s %s%s, %s.", it, has, least, countLarge(c.objects, "file", "files"), units.Size(c.bytes))
	}
	so, where, result := "so", "", "nothing was moved"
	switch {
	case n.Operation == wire.OperationDelete:
		where, result = " to the trash", "nothing was deleted"
		if c.unknown != nil { // which can be about that too
			so = "so unless the bucket keeps versions,"
		}
	case n.Name != "":
		result = "it was not renamed"
	}
	say(a.errOut, " This service cannot rename, %s it copies every file%s, and then the original goes.\n", so, where)
	requests := "is about " + countLarge(c.requests, "request", "requests")
	switch {
	case c.unknown != nil && c.objects == 0:
		requests = "can be very many requests"
	case !c.complete:
		requests = "is at least " + countLarge(c.requests, "request", "requests")
	}
	say(a.errOut, "That %s, and it can charge for them.\n", requests)
	say(a.errOut, "If the bucket keeps versions, the old ones stay under the old name and take up space.\n")
	say(a.errOut, "Files with an encryption key or rights of their own get those of the bucket. So do files with a storage class\n")
	say(a.errOut, "that filebridge does not know, such as NEARLINE.\nGo on? [y/N] ")
	return a.agrees(ctx, result)
}

// agrees reads the answer to a question that ends with [y/N]. Everything but a yes is an error with the text no.
func (a *app) agrees(ctx context.Context, no string) error {
	reply, err := a.readLine(ctx)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(reply)) {
	case "y", "yes":
		return nil
	}
	return errors.New(no)
}

// counting adds up what a service has to copy.
type counting struct {
	*app
	stores map[string]wire.Connection // those of the things. Counts says which ones lead to an object store

	things                   int // that are copied
	name                     string
	objects, bytes, requests int64
	over                     int64 // how many of the requests can be too many, see askedFor
	complete                 bool
	unknown                  *wire.Error // why nobody can say how much one of them has
}

// folderOfThings is a folder with something that is moved or deleted.
type folderOfThings struct {
	at      wire.Location
	entries map[string]wire.Entry // by path
	files   []wire.Size           // the answers for some of them. The list has the sizes of the others
}

// folderOf returns the place of the folder that something is in.
func folderOf(at wire.Location) wire.Location {
	at.Path = at.Path[:max(0, strings.LastIndex(at.Path, "/"))]
	return at
}

// count asks for the size of everything that is in an object store. If nobody can say it, that is no failure, but the user
// has to know: it can be as large as anything.
func (c *counting) count(ctx context.Context, n wire.NewTransfer) error {
	c.complete = true
	var all []wire.Location
	chosen := map[wire.Location]bool{}
	for _, source := range n.Sources {
		if !chosen[source.Location] {
			store, err := c.connectionOf(ctx, source.Connection)
			if err != nil {
				return err // nobody knows whether that is an object store
			}
			if store.Counts {
				saved, err := c.saved(ctx)
				if err != nil {
					return err // nor whether it stays there: two connections can be folders of one bucket
				}
				if n.Target != nil && !canBeRenamed(saved, source.Location, *n.Target) {
					return nil // that copies everything through this computer anyway
				}
				all = append(all, source.Location)
			}
		}
		chosen[source.Location] = true
	}
	// The queue takes each thing once too, and what is inside of another one goes along with it.
	all = slices.DeleteFunc(all, func(at wire.Location) bool { return isInOneOf(chosen, at) })
	isMany := len(all) > fewThings
	if isMany { // what is in one folder comes one after the other, see read
		slices.SortStableFunc(all, func(a, b wire.Location) int {
			return cmp.Or(cmp.Compare(a.Connection, b.Connection), cmp.Compare(folderOf(a).Path, folderOf(b).Path))
		})
	}
	copiesNothing := map[wire.Location]bool{} // the buckets that keep versions
	folder := &folderOfThings{}
	start := time.Now()
	for i := range all {
		if copiesNothing[c.bucketOf(all[i])] {
			continue
		}
		if i > 0 && time.Since(start) > countingLimit {
			c.leaveOut(all[i:], copiesNothing, &wire.Error{Message: "counting takes too long"})
			break
		}
		if isMany && folder.at != folderOf(all[i]) {
			folder = c.read(ctx, all[i:])
		}
		at := all[i]
		entry := folder.entries[at.Path] // without a kind if the list does not have it
		isSized := entry.Kind == wire.File && entry.Size != nil
		if isSized {
			if most, least := askedFor(folder.files, *entry.Size); most > 0 {
				c.add(at, wire.Size{Objects: 1, Bytes: *entry.Size, Complete: true, Requests: most})
				c.over += most - least
				continue
			}
		}
		var size wire.Size
		query := url.Values{"path": {at.Path}, "for": {string(n.Operation)}}
		if entry.Kind != "" {
			query.Set("kind", string(entry.Kind))
		}
		if _, err := c.call(ctx, http.MethodGet, connectionPath(at.Connection, "/size?"+query.Encode()), nil, &size); err != nil {
			e, isAnswer := errors.AsType[*wire.Error](err)
			if !isAnswer {
				return err // which says nothing about the copies
			}
			if e.Code == wire.CodePathNotFound || e.Code == wire.CodeBadRequest {
				continue // nothing of that is copied, and the transfer says why
			}
			// The others would only wait for the same service.
			c.leaveOut(all[i:], copiesNothing, e)
			break
		}
		if e := size.Refused; e != nil {
			if len(n.Sources) == 1 {
				return &wire.Error{Code: e.Code, Message: e.Message, Details: e.Details}
			}
			continue // the others go, and the transfer says why this one stays
		}
		if size.Way != wire.WayCopy {
			copiesNothing[c.bucketOf(at)] = true
			continue
		}
		// Otherwise the list is old, or the service leaves out the sizes in it. Then all files have 0 bytes there, also the one
		// that is really empty. So that one stands for others only after a list has said the size of another file.
		if isSized && size.Bytes == *entry.Size && (size.Bytes > 0 || len(folder.files) > 0) {
			folder.files = append(folder.files, size)
		}
		c.add(at, size)
	}
	if !c.complete { // so that it is true that there are at least that many
		c.requests -= c.over
	}
	return ctx.Err()
}

// askedFor returns how many requests a file takes at most and at least by the answers for others, or 0 if the engine has to
// be asked. A large file is copied in parts, and each part is a request. So a larger file never takes fewer of them. Its number
// is good enough for all with at least half of its size, and if a smaller one takes as many, for all between the two.
func askedFor(files []wire.Size, bytes int64) (most, least int64) {
	var above, below *wire.Size
	for i := range files {
		one := &files[i]
		if one.Bytes >= bytes && (above == nil || one.Bytes < above.Bytes) {
			above = one
		}
		if one.Bytes <= bytes && (below == nil || one.Bytes > below.Bytes) {
			below = one
		}
	}
	if below != nil {
		least = below.Requests
	}
	if above == nil || above.Bytes/2 > bytes && above.Requests > least {
		return 0, 0
	}
	return max(above.Requests, least), least
}

// canBeRenamed reports whether one new name at the server can bring something from one place to another. The engine has the same rule, see
// lens.Table.Meet: one server has both, and they are encrypted with the same keys.
func canBeRenamed(all []wire.Connection, thing, folder wire.Location) bool {
	return slices.Equal(wayOf(all, thing), wayOf(all, folder))
}

// wayOf returns the encrypted folders through which a place leads, and the server at the end.
func wayOf(all []wire.Connection, at wire.Location) (way []string) {
	for range lens.Most {
		i := slices.IndexFunc(all, func(c wire.Connection) bool { return c.ID == at.Connection })
		if i < 0 || len(all[i].BuildsOn) == 0 {
			break
		}
		base := all[i].BuildsOn[0]
		switch all[i].Type {
		case encrypted:
			way = append(way, at.Connection)
		case "combine":
			name, rest, _ := strings.Cut(at.Path, "/")
			part := slices.IndexFunc(all[i].BuildsOn, func(r wire.Reference) bool { return r.Name == name })
			if part < 0 {
				return append(way, at.Connection)
			}
			base, at.Path = all[i].BuildsOn[part], rest
		}
		at = below(base.Connection, base.Path, at.Path)
	}
	return append(way, at.Connection)
}

// leaveOut is for the rest of the things if nobody can say how much they have. Nothing is copied of those in a bucket that
// keeps versions.
func (c *counting) leaveOut(rest []wire.Location, copiesNothing map[wire.Location]bool, why *wire.Error) {
	c.complete, c.unknown, c.name = false, why, nameOf(rest[0])
	for _, at := range rest {
		if !copiesNothing[c.bucketOf(at)] {
			c.things++
		}
	}
}

func (c *counting) add(at wire.Location, size wire.Size) {
	c.things++
	c.name = nameOf(at)
	c.objects += size.Objects
	c.bytes += size.Bytes
	c.requests += size.Requests
	c.complete = c.complete && size.Complete
}

// connectionOf is app.connectionOf, but asks only once, and does not hide an error. Nothing is copied from a connection that is
// not there, and the transfer says so.
func (c *counting) connectionOf(ctx context.Context, id string) (wire.Connection, error) {
	known, isKnown := c.stores[id]
	if !isKnown {
		var err error
		if known, err = c.readConnection(ctx, id); err != nil && wire.CodeOf(err) != wire.CodeNotFound {
			return known, err
		}
		c.stores[id] = known
	}
	return known, nil
}

// bucketOf returns the place of the bucket that something is in. The root of a connection can be the list of all buckets.
func (c *counting) bucketOf(at wire.Location) wire.Location {
	at.Path, _, _ = strings.Cut(at.Path, "/")
	if strings.Trim(c.stores[at.Connection].Root, "/") != "" {
		at.Path = ""
	}
	return at
}

// read returns the folder of the first of these things. If its list fails or takes too long, the engine is asked about each
// thing. It puts the things of this folder in order: the largest file, the smallest one, and then the others from the largest
// one on, because so the engine is asked about the fewest of them, see askedFor.
func (c *counting) read(ctx context.Context, things []wire.Location) *folderOfThings {
	folder := &folderOfThings{at: folderOf(things[0]), entries: map[string]wire.Entry{}}
	ctx, cancel := context.WithTimeout(ctx, countingLimit)
	defer cancel()
	var list wire.Listing
	if _, err := c.call(ctx, http.MethodGet, connectionPath(folder.at.Connection, "/files?"+url.Values{"path": {folder.at.Path}}.Encode()), nil, &list); err != nil {
		return folder
	}
	for _, entry := range list.Entries {
		if _, isThere := folder.entries[entry.Path]; isThere {
			entry.Kind = "" // a file and a folder can have the same name there
		}
		folder.entries[entry.Path] = entry
	}
	if n := slices.IndexFunc(things, func(at wire.Location) bool { return folderOf(at) != folder.at }); n >= 0 {
		things = things[:n]
	}
	sizeOf := func(at wire.Location) int64 {
		if entry := folder.entries[at.Path]; entry.Kind == wire.File && entry.Size != nil {
			return *entry.Size
		}
		return math.MaxInt64 // the engine is asked about each of these
	}
	slices.SortStableFunc(things, func(a, b wire.Location) int { return cmp.Compare(sizeOf(b), sizeOf(a)) })
	first, last := slices.IndexFunc(things, func(at wire.Location) bool { return sizeOf(at) < math.MaxInt64 }), len(things)-1
	if first >= 0 && last > first {
		smallest := things[last]
		copy(things[first+2:], things[first+1:last])
		things[first+1] = smallest
	}
	return folder
}

// readConnection returns what the engine says about a connection, and nothing about this computer.
func (a *app) readConnection(ctx context.Context, id string) (c wire.Connection, err error) {
	if id == wire.LocalID {
		return c, nil
	}
	if _, err = a.call(ctx, http.MethodGet, connectionPath(id, ""), nil, &c); err != nil {
		return wire.Connection{}, err
	}
	return c, nil
}

// connectionOf is readConnection for a hint or the choice of a word, which can do without an answer.
func (a *app) connectionOf(ctx context.Context, id string) wire.Connection {
	c, _ := a.readConnection(ctx, id)
	return c
}

// whatIsPaused is what is said about the work so far after a pause. In an object store, that can be a part of a folder.
func (a *app) whatIsPaused(ctx context.Context, t wire.Transfer) string {
	inStore := ""
	switch {
	case t.Originals != nil:
	case t.Operation == wire.OperationMove:
		inStore = "Until then, a file can be at its old place, at the new one or at both."
	case t.Operation == wire.OperationDelete:
		inStore = "What has been deleted so far is in the trash, but the list shows a folder only when all of it is there."
	}
	if inStore != "" && len(t.Sources) > 0 && a.connectionOf(ctx, t.Sources[0].Connection).Counts {
		return inStore
	}
	return wordsFor(t).paused
}

// These are the words of the engine for something that nobody can give up any more: all of it is at its new place, or a
// bucket is hiding it. A warning has no code.
var goesOn = regexp.MustCompile(`(?s)^(?:All of ".*" is at its new place\b|".*" is on its way (?:to|back from) the trash\b)`)

// goesBack are the words of the engine for something that can still be given up.
var goesBack = regexp.MustCompile(`(?s)^(?:(?:The copies|Copies) of "|".*" is being counted, and nothing has happened to it yet\.)`)

// warningsOf returns what somebody has to know about a transfer. Of one that is active, the engine also says what it works
// on, and there is nothing to warn about in that.
func warningsOf(t wire.Transfer) []string {
	if t.State != wire.TransferActive {
		return t.Warnings
	}
	return slices.DeleteFunc(slices.Clone(t.Warnings), func(warning string) bool { return goesOn.MatchString(warning) || goesBack.MatchString(warning) })
}

// goingOn returns how many things of a transfer get to their new place whatever somebody does, and how many are open. If
// both are the same, resuming and cancelling do the same.
func goingOn(t wire.Transfer) (going, open int64) {
	if copiesFiles(t) || t.Operation == wire.OperationErase || t.State == wire.TransferFinished {
		return 0, 0
	}
	// Only the warnings say it. The numbers can still be about something that has just ended.
	for _, warning := range t.Warnings {
		if goesOn.MatchString(warning) {
			going++
		}
	}
	return going, t.Files.Total - t.Files.Done - t.Files.Failed - t.Files.Skipped
}

// isBeingFinished reports whether nothing of a transfer can be given up any more.
func isBeingFinished(t wire.Transfer) bool {
	going, open := goingOn(t)
	return going > 0 && going >= open
}

// sayHowToUndo names the way back from what filebridge is finishing.
func (a *app) sayHowToUndo(w io.Writer, t wire.Transfer) {
	switch {
	case t.Operation == wire.OperationDelete:
		say(w, "Afterwards, put it back with: %s\n", a.command("transfers", "restore", t.ID))
	case t.Operation == wire.OperationMove && t.Name != "" && len(t.Sources) == 1:
		say(w, "Afterwards, give it its old name again with: %s\n", a.command("rename", quote(printTarget(t)), named(nameOf(t.Sources[0]))))
	case t.Operation == wire.OperationMove: // where it can have got another name
		say(w, "Afterwards, move it back with: %s\n", a.command("mv", "SOURCE...", "TARGET"))
	case t.Operation == wire.OperationRestore:
		say(w, "Afterwards, delete it again with: %s\n", a.command("rm", "PATH..."))
	}
}

// tooLate is said when somebody could think that a transfer can still be given up.
const tooLate = "It cannot be given up any more: resume and cancel both finish it."

// allThere are the words of the engine for something that has failed although all of it is at its new place.
var allThere = regexp.MustCompile(`(?s)^all of ".*" is (?:at ".*"|in the trash), but .* old place`)

func isAllThere(item wire.TransferItem) bool {
	return item.Error != nil && allThere.MatchString(item.Error.Message)
}

// describeObjects says how far an object store is with the files of what it works on now.
func describeObjects(t wire.Transfer) string {
	o := t.Objects
	progress := ": " + grouped(o.Done) + " of " + grouped(o.Total) + " files"
	switch o.Phase {
	case wire.ObjectsCounting:
		return "counting, " + grouped(o.Total) + " files so far"
	case wire.ObjectsCopying:
		return "copying on the server" + progress
	case wire.ObjectsChecking:
		return "checking the files"
	case wire.ObjectsUndoing:
		return "taking the copies back"
	}
	// Where the bucket keeps versions, this is all that happens, and there were no copies whose originals could go.
	switch t.Operation {
	case wire.OperationDelete:
		return "putting into the trash" + progress
	case wire.OperationRestore:
		return "taking out of the trash" + progress
	}
	return "removing the originals" + progress
}

// sayHowThingsAreDeleted explains a check of a connection.
func (a *app) sayHowThingsAreDeleted(c wire.Check) {
	switch c.Trash {
	case wire.WayFolder:
		say(a.out, "Deleted things go to the trash, a folder beside them.\n")
	case wire.WayVersions:
		how := "."
		if c.Days == nil {
			how = ". Its rules may delete them for good, and nobody could read the rules (s3:GetLifecycleConfiguration)."
		} else if *c.Days > 0 {
			how = " for " + count(int64(*c.Days), "day", "days") + ", as its rules say."
		}
		say(a.out, "The bucket hides deleted things and keeps them%s\n", how)
	case wire.WayCopy:
		say(a.out, "This service cannot rename. It copies every file that is moved or deleted, and then the original goes.\n")
		if c.Days != nil {
			say(a.out, "The rules of the bucket delete what is in the trash after %s.\n", count(int64(*c.Days), "day", "days"))
		}
	case wire.WayNone:
		say(a.out, "filebridge cannot move, rename or delete anything there.\n")
	}
	if c.Conditions != nil && !*c.Conditions {
		a.warn([]string{"This server does not protect files that somebody writes meanwhile. While something is moved or deleted there, do not write to its old or its new place."})
	}
}

// countLarge is count for numbers that are large most of the time.
func countLarge(n int64, one, many string) string {
	if n == 1 {
		return count(n, one, many)
	}
	return grouped(n) + " " + many
}

// grouped writes a number so that people can read it if it is large.
func grouped(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for i := len(digits) - 3; i > 0 && digits[i-1] != '-'; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}
