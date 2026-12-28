package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/links"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// untilFormat is how a text says when a link ends. The screens write it in the same way.
const untilFormat = "2 January 2006, 15:04"

func (a *app) shareCommand() *cobra.Command {
	const usual = "1d"
	var length string
	var yes bool
	c := &cobra.Command{
		Use:   "share ID:PATH",
		Short: "Make a link with which others can open a file",
		Long: `Make a link with which everybody who has it can open one file, without an account and without a password.
So far that is possible for files in S3.

Nobody can take back a link to S3 before its end, which is after 7 days at the latest, so choose a short time.
It is for the name: who opens it gets the file that has the name by then, also if you have replaced, renamed or
deleted this one.

The command says who can open the file and until when, and asks. Without a terminal it wants --yes, so that no
script shares something by accident. Then it prints the address, and nothing else, on standard output. filebridge
does not keep the address, so nobody can show it again. If it is lost, make a new link.`,
		Example: `  filebridge share c_abcdefghijkl:bucket/report.pdf
  filebridge share c_abcdefghijkl:bucket/report.pdf --for 7d --yes`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			at, err := a.parsePlace(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			work, _, err := parseAge("for", length)
			if err != nil {
				return err
			}
			return a.share(cmd.Context(), at, work, cmd.Flags().Changed("for"), yes)
		},
	}
	c.Flags().StringVar(&length, "for", usual, "how long the link works: a `time` with h, d or w, such as 12h or 7d")
	c.Flags().BoolVar(&yes, "yes", false, "do not ask")
	return c
}

func (a *app) linksCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "links [ID|ID:PATH]",
		Short: "List the links to files that still work",
		Long: `List the links to files that filebridge has made and that still work, the newest first. With the ID of a
connection, only those of that one, and with a path, only those to that file or to what is in that folder. A
connection that is built on another one has no links of its own, so these are the links to what is there. For an
encrypted folder, they can be those to any file in it.

Links that somebody has made with another program are not in the list. filebridge does not keep the address of a
link, so the list does not have it. A link leaves the list when it ends, and not before: if you rename or delete
the file, the link opens whatever file gets that name next.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var at wire.Location // everything
			if len(args) > 0 {
				var err error
				if at, err = a.parseConnection(cmd.Context(), args[0]); err != nil {
					return err
				}
			}
			at.Path = strings.TrimRight(at.Path, "/")
			return a.listLinks(cmd.Context(), at)
		},
	}
}

// linksPath is the route for the list. Empty words stand for everything.
func linksPath(id, path string) string {
	query := url.Values{}
	if id != "" {
		query.Set("connection", id)
	}
	if path != "" {
		query.Set("path", path)
	}
	return "/v1/links?" + query.Encode()
}

// share makes a link that works for a length of time. If nobody has chosen that, it can be shorter, and the question says until when.
func (a *app) share(ctx context.Context, at wire.Location, work time.Duration, isChosen, yes bool) error {
	if err := a.canAsk("share", "makes a link", yes); err != nil {
		return err
	}
	a.about = at.Connection
	var found wire.LinksAt
	route := connectionPath(at.Connection, "/links")
	if _, err := a.call(ctx, http.MethodGet, route+"?"+url.Values{"path": {at.Path}}.Encode(), nil, &found); err != nil {
		return err
	}
	if found.Offer.Refused != nil {
		return found.Offer.Refused.AsError()
	}
	if longest := time.Duration(found.Offer.Longest) * time.Second; longest > 0 && work > longest {
		if isChosen && work > longest+links.Late {
			say(a.errOut, "Without --for, a link works for one day, or for as long as it can.\n")
			return links.TooLong(longest)
		}
		work = longest
	}
	ends := time.Now().Add(work)
	for _, sentence := range linkTerms(found.Offer, ends) {
		say(a.errOut, "%s\n", sentence)
	}
	if n := int64(len(found.Links)); n > 0 {
		say(a.errOut, "%s\n", count(n, "link to it works already.", "links to it work already."))
	}
	if !yes {
		say(a.errOut, "Make the link? [y/N] ")
		if err := a.agrees(ctx, "nothing was shared"); err != nil {
			return err
		}
	}
	var made wire.SharedLink
	n := wire.NewLink{Path: at.Path, Kind: wire.File, Opens: wire.OpensAnyone, Ends: &ends}
	data, err := a.call(ctx, http.MethodPost, route, n, &made)
	if err != nil {
		if !errors.As(err, new(*wire.Error)) && !errors.Is(err, home.ErrNoEngine) { // only the answer is missing
			say(a.errOut, "The engine has not answered. Perhaps the link was made, and nobody has got its address. See if there is a new one with: %s\n", a.command("links", at.Connection))
		}
		return err
	}
	if !a.json {
		data = []byte(escape(made.Address))
	}
	if _, err := fmt.Fprintf(a.out, "%s\n", data); err != nil {
		return fmt.Errorf("the link was made, but its address could not be written, and nobody can show it again; make a new one: %w", err)
	}
	if !a.json {
		a.warn(made.Warnings)
	}
	return nil
}

// linkTerms says who can open a file through a link, and what cannot be undone. The screens say the same: see
// ui/src/lib/links.cases.json.
func linkTerms(offer wire.LinkOffer, ends time.Time) []string {
	terms := []string{"Everybody who has this link can open the file, without signing in, until " + ends.Local().Format(untilFormat) + "."}
	if !offer.Removable {
		terms = append(terms, "Nobody can take this link back before that. It only ends earlier if you delete the key of this connection at the service.",
			"The link is for the name: who opens it gets the file that has this name by then, also a new one after you have replaced, renamed or deleted this one.")
	}
	if offer.KeyEnds {
		terms = append(terms, "The key of this connection is a temporary one. The link ends with it, and nobody knows when that is.")
	}
	if offer.Pays {
		terms = append(terms, "The service can charge you for each download.")
	}
	return terms
}

// listLinks also asks for what is below a place in a connection that is built on others: a link belongs to the one whose key has signed it, and
// an empty list would say that nobody else can open a file there.
func (a *app) listLinks(ctx context.Context, at wire.Location) error {
	places := []wire.Location{at}
	var unknown error // whether it is built on others, because the store is locked. The list of links is not in it
	if at.Connection != "" && at.Connection != wire.LocalID {
		var saved []wire.Connection
		saved, unknown = a.saved(ctx)
		places = stepsOf(saved, at, true, 0)
	}
	all := []wire.MadeLink{}
	for _, place := range places {
		var some []wire.MadeLink
		if _, err := a.call(ctx, http.MethodGet, linksPath(place.Connection, place.Path), nil, &some); err != nil {
			return err
		}
		for _, l := range some { // two folders side by side can be in each other
			if !slices.ContainsFunc(all, func(known wire.MadeLink) bool { return known.ID == l.ID }) {
				all = append(all, l)
			}
		}
	}
	if len(all) == 0 && unknown != nil {
		return unknown
	}
	slices.SortStableFunc(all, func(x, y wire.MadeLink) int { return y.CreatedAt.Compare(x.CreatedAt) })
	if a.json {
		return json.NewEncoder(a.out).Encode(all)
	}
	if len(all) == 0 {
		a.done("No link of filebridge works there.")
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	say(w, "FILE\tWORKS UNTIL\tMADE\n")
	for _, l := range all {
		say(w, "%s\t%s\t%s\n", printPlace(wire.Location{Connection: l.Connection, Path: l.Path}), until(l.Ends), l.CreatedAt.Local().Format(untilFormat))
	}
	return w.Flush()
}

func until(ends *time.Time) string {
	if ends == nil {
		return "without an end"
	}
	return ends.Local().Format(untilFormat)
}

// stillShared is about the links of a connection that somebody has removed.
func stillShared(all []wire.MadeLink) string {
	last := all[0].Ends
	for _, l := range all {
		if last != nil && (l.Ends == nil || l.Ends.After(*last)) {
			last = l.Ends
		}
	}
	if len(all) == 1 {
		return "1 link to a file there still works until " + until(last) + ". It is off the list too."
	}
	return fmt.Sprintf("%d links to files there still work, the last one until %s. They are off the list too.", len(all), until(last))
}
