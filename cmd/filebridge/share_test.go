package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fakeServices are those of fakeEngine.
type fakeServices struct {
	offer  wire.LinkOffer
	links  []wire.MadeLink
	noLink error        // the answer of LinksAt and MakeLink, if set
	asking func()       // called by LinksAt, if set
	making func() error // called by MakeLink, if set
	asked  []string
	made   []wire.NewLink

	versions  wire.FileVersions
	noVersion error // the answer about versions, if set
}

const madeAddress = "https://store.example/bucket/a.txt?X-Amz-Expires=60&X-Amz-Signature=5ec7e7"

func (s *fakeServices) LinksAt(_ context.Context, at wire.Location, kind wire.EntryKind) (wire.LinksAt, error) {
	s.asked = append(s.asked, at.Connection+":"+at.Path+" "+string(kind))
	if s.asking != nil {
		s.asking()
	}
	found := wire.LinksAt{Offer: s.offer}
	for _, l := range s.links {
		found.Links = append(found.Links, wire.SharedLink{ID: l.ID, Ends: l.Ends})
	}
	return found, s.noLink
}

func (s *fakeServices) MakeLink(_ context.Context, _ string, n wire.NewLink) (wire.SharedLink, error) {
	s.made = append(s.made, n)
	if s.making != nil {
		if err := s.making(); err != nil {
			return wire.SharedLink{}, err
		}
	}
	return wire.SharedLink{ID: "l_1", Address: madeAddress, Path: n.Path, Opens: n.Opens, Ends: n.Ends, Warnings: []string{"This link only works inside of your network."}}, s.noLink
}

func (s *fakeServices) Links(_ context.Context, connection, path *string) ([]wire.MadeLink, error) {
	what := "links"
	for _, word := range []*string{connection, path} {
		if word != nil {
			what += " " + *word
		}
	}
	s.asked = append(s.asked, what)
	return s.links, nil
}

func onS3(t *testing.T) *fakeEngine {
	f := startFake(t)
	f.services.offer = wire.LinkOffer{Opens: []string{wire.OpensAnyone}, Longest: 7 * 24 * 3600, MustEnd: true, Pays: true}
	return f
}

// The web screens use the same table, so that both say the same before somebody shares a file.
func TestTermsLikeTheWebScreens(t *testing.T) {
	table, err := os.ReadFile("../../ui/src/lib/links.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name  string
		Offer wire.LinkOffer
		Ends  string
		Terms []string
	}
	if err := json.Unmarshal(table, &cases); err != nil || len(cases) < 3 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		ends, err := time.ParseInLocation("2006-01-02T15:04:05", c.Ends, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		if got := linkTerms(c.Offer, ends.UTC()); !slices.Equal(got, c.Terms) {
			t.Errorf("%s:\n%s\nwant\n%s", c.Name, strings.Join(got, "\n"), strings.Join(c.Terms, "\n"))
		}
	}
}

// The address stands alone on standard output, for a script. Everything that people have to know is beside it.
func TestShare(t *testing.T) {
	for _, test := range []struct {
		args  []string
		works time.Duration
	}{
		{nil, 24 * time.Hour}, {[]string{"--for", "7d"}, 7 * 24 * time.Hour}, {[]string{"--for", "1h"}, time.Hour},
	} {
		f := onS3(t)
		f.services.links = []wire.MadeLink{{ID: "l_0", Ends: new(time.Now().Add(time.Hour))}}
		r := f.run(t, "", append([]string{"share", "c_1:docs/a.txt", "--yes"}, test.args...)...)
		if r.code != exitOK || r.out != madeAddress+"\n" {
			t.Errorf("%q: got %+v", test.args, r)
		}
		contains(t, "share", r.errOut, "Everybody who has this link can open the file, without signing in, until "+time.Now().Add(test.works).Format("2 January 2006, "),
			"Nobody can take this link back", "charge you for each download", "1 link to it works already.", "Warning: This link only works inside of your network.", "!Make the link?", "!Signature")
		if len(f.services.made) != 1 {
			t.Fatalf("%q: %d links were made", test.args, len(f.services.made))
		}
		n := f.services.made[0]
		if left := time.Until(*n.Ends); n.Path != "docs/a.txt" || n.Kind != wire.File || n.Opens != wire.OpensAnyone || left > test.works || left < test.works-time.Minute {
			t.Errorf("%q: asked for %+v, which works for %v", test.args, n, left)
		}
	}
	f := onS3(t)
	r := f.run(t, "", "share", "c_1:docs/a.txt", "--yes", "--json")
	var made wire.SharedLink
	if err := json.Unmarshal([]byte(r.out), &made); err != nil || made.Address != madeAddress {
		t.Errorf("got %+v, %v", r, err)
	}
}

func TestShareRefuses(t *testing.T) {
	for name, test := range map[string]struct {
		change func(f *fakeEngine)
		args   []string
		code   int
		text   string
	}{
		"without a terminal": {nil, []string{"c_1:a"}, exitUsage, `"share" asks before it makes a link; without a terminal or with --json, add --yes`},
		"a wrong time":       {nil, []string{"c_1:a", "--yes", "--for", "1 day"}, exitUsage, "--for needs a whole number with h, d or w, such as 12h or 7d,"},
		"an empty variable":  {nil, []string{"c_1:a", "--yes", "--for", ""}, exitUsage, "--for needs"},
		"no file":            {nil, []string{"", "--yes"}, exitUsage, "a path is empty"},
		"two files":          {nil, []string{"c_1:a", "c_1:b", "--yes"}, exitUsage, `"c_1:b" is one too many; the command is written like this: filebridge share ID:PATH`},
		"too long":           {nil, []string{"c_1:a", "--yes", "--for", "8d"}, exitError, "at most 7 days"},
		"the engine refuses": {func(f *fakeEngine) {
			f.services.offer = wire.LinkOffer{Refused: &wire.ErrorPayload{Code: wire.CodeNotSupported, Message: "S3 has no links to folders"}}
		}, []string{"c_1:a", "--yes"}, exitError, "S3 has no links to folders (not_supported)"},
		"nothing is there": {func(f *fakeEngine) { f.services.noLink = wire.Errorf(wire.CodePathNotFound, "there is no file") }, []string{"c_1:a", "--yes"}, exitError, "there is no file (path_not_found)"},
	} {
		f := onS3(t)
		if test.change != nil {
			test.change(f)
		}
		r := f.run(t, "", append([]string{"share"}, test.args...)...)
		if r.code != test.code || r.out != "" || !strings.Contains(r.errOut, test.text) || len(f.services.made) > 0 {
			t.Errorf("%s: got %+v, made %+v", name, r, f.services.made)
		}
	}
}

// The address is only in the answer. If it does not get out, a script must not take that for a success, and nobody for a link that was
// not made.
func TestShareWithoutAnAddress(t *testing.T) {
	for _, args := range [][]string{{"share", "c_1:a", "--yes"}, {"share", "c_1:a", "--yes", "--json"}} {
		f := onS3(t)
		var errOut strings.Builder
		if code := run(t.Context(), append([]string{"--home", f.home}, args...), noInput(t), noRoom{}, &errOut); code != exitError || len(f.services.made) != 1 {
			t.Errorf("%q: exit code %d, made %+v", args, code, f.services.made)
		}
		contains(t, "no room", errOut.String(), "the link was made, but its address could not be written, and nobody can show it again; make a new one: no room", "!Signature")
		f.services.making = func() error { return wire.Errorf(wire.CodeRemoteDenied, "nothing is shared") }
		if r := f.run(t, "", args...); r.code != exitError || !strings.Contains(r.errOut, "nothing is shared") || strings.Contains(r.errOut, "erhaps") {
			t.Errorf("%q: with a refusal: got %+v", args, r)
		}
		f.services.making = func() error { panic(http.ErrAbortHandler) }
		r := f.run(t, "", args...)
		f.server.Close() // it waits for the request, which has no other end that the test can see
		if r.code != exitError || r.out != "" || len(f.services.made) != 3 || !strings.Contains(r.errOut, "The engine has not answered. Perhaps the link was made, and nobody has got its address. See if there is a new one with: filebridge --home "+quote(f.home)+" links c_1\n") {
			t.Errorf("%q: without an answer: got %+v, made %+v", args, r, f.services.made)
		}

		// The engine ends while the question waits for an answer, so the request goes nowhere.
		f = onS3(t)
		f.services.asking = func() {
			f.server.Config.SetKeepAlivesEnabled(false)
			f.server.Listener.Close()
		}
		if r := f.run(t, "", args...); r.code != exitError || len(f.services.asked) != 1 || !strings.Contains(r.errOut, "Start it with: ") || strings.Contains(r.errOut, "erhaps") {
			t.Errorf("%q: without an engine: got %+v, asked %q", args, r, f.services.asked)
		}
	}
}

// noRoom is a full disk.
type noRoom struct{}

func (noRoom) Write([]byte) (int, error) { return 0, errors.New("no room") }

// A temporary key that ends in three hours: without --for, the link works for that long, and the question says so.
func TestShareWithAKeyThatEnds(t *testing.T) {
	f := onS3(t)
	// A key that was good for an hour a moment ago. Nobody can type 59 minutes.
	f.services.offer.Longest = 3599
	if r := f.run(t, "", "share", "c_1:a", "--yes", "--for", "1h"); r.code != exitOK || len(f.services.made) != 1 || time.Until(*f.services.made[0].Ends) > 3599*time.Second {
		t.Errorf("got %+v, made %+v", r, f.services.made)
	}
	f.services.offer.Longest = 40 * 60
	if r := f.run(t, "", "share", "c_1:a", "--yes", "--for", "1h"); r.code != exitError || !strings.Contains(r.errOut, "Without --for, a link works for one day, or for as long as it can.\n") || !strings.Contains(r.errOut, "at most 40 minutes") {
		t.Errorf("got %+v", r)
	}
	f.services.made = nil
	f.services.offer.Longest = 3 * 3600
	if r := f.run(t, "", "share", "c_1:a", "--yes"); r.code != exitOK || len(f.services.made) != 1 || time.Until(*f.services.made[0].Ends) > 3*time.Hour {
		t.Errorf("got %+v, made %+v", r, f.services.made)
	}
	if r := f.run(t, "", "share", "c_1:a", "--yes", "--for", "1d"); r.code != exitError || !strings.Contains(r.errOut, "at most 3 hours") {
		t.Errorf("got %+v", r)
	}
}

func TestLinks(t *testing.T) {
	ends := time.Date(2027, 1, 4, 10, 30, 0, 0, time.Local)
	f := startFake(t)
	r := f.run(t, "", "links")
	if r.code != exitOK || r.out != "No link of filebridge works there.\n" {
		t.Errorf("got %+v", r)
	}
	f.services.links = []wire.MadeLink{
		{ID: "l_2", Connection: "c_1", Path: "Ağrı/evil\x1b[2J.pdf", Ends: &ends, CreatedAt: ends.Add(-time.Hour)},
		{ID: "l_1", Connection: "c_2", Path: "a.txt", Ends: new(ends.Add(-time.Minute)), CreatedAt: ends.Add(-2 * time.Hour)},
	}
	r = f.run(t, "", "links")
	contains(t, "links", r.out, "FILE ", "WORKS UNTIL", `c_1:Ağrı/evil\x1b[2J.pdf  4 January 2027, 10:30  4 January 2027, 09:30`, "c_2:a.txt ")
	f.run(t, "", "links", "c_1")
	f.run(t, "", "links", "c_1:docs/")
	if got := strings.Join(f.services.asked, "|"); got != "links|links|links c_1|links c_1 docs" {
		t.Errorf("asked %s", got)
	}
	// A folder of another connection has no links of its own, and an empty list would say that nobody else can open its files.
	f.listed = []wire.Connection{
		{ID: "c_1", Label: "bucket", Type: "s3"}, {ID: "c_docs", Label: "Docs", Type: "alias", BuildsOn: []wire.Reference{{Connection: "c_1", Path: "docs"}}},
		{ID: "c_vault", Label: "Vault", Type: "crypt", BuildsOn: []wire.Reference{{Connection: "c_1", Path: "vault"}}},
		{ID: "c_all", Label: "All", Type: "combine", BuildsOn: []wire.Reference{{Connection: "c_docs", Name: "docs"}, {Connection: "c_vault", Name: "vault"}, {Connection: "c_2", Name: "other"}}},
		{ID: "c_small", Label: "Small", Type: "compress", BuildsOn: []wire.Reference{{Connection: "c_1", Path: "archive"}}},
	}
	for arg, want := range map[string]string{
		"Docs": "links c_docs|links c_1 docs", "c_docs:2026/a.txt": "links c_docs 2026/a.txt|links c_1 docs/2026/a.txt",
		"Vault:letter.txt":      "links c_vault letter.txt|links c_1 vault",                                                                               // its name in the bucket is another one
		"Small:2026/report.txt": "links c_small 2026/report.txt|links c_1 archive/2026", "Small:report.txt": "links c_small report.txt|links c_1 archive", // as report.txt.bin
		"All": "links c_all|links c_docs|links c_1 docs|links c_vault|links c_1 vault|links c_2", "All:docs/x": "links c_all docs/x|links c_docs x|links c_1 docs/x",
	} {
		f.services.asked = nil
		r := f.run(t, "", "links", arg)
		if got := strings.Join(f.services.asked, "|"); got != want || strings.Count(r.out, "a.txt") != 1 || strings.Index(r.out, "evil") > strings.Index(r.out, "a.txt") {
			t.Errorf("%s: asked %s, want %s; got %+v", arg, got, want, r)
		}
	}
	if r := f.run(t, "", "links", "--json", "Docs"); r.code != exitOK || strings.Count(r.out, `"id":"l_1"`) != 1 {
		t.Errorf("got %+v", r)
	}
	f.listed = nil
	for _, arg := range []string{"", ":docs"} {
		if r := f.run(t, "", "links", arg); r.code != exitUsage || !strings.Contains(r.errOut, "the ID of the connection is empty") {
			t.Errorf("%q: got %+v", arg, r)
		}
	}
	// The links go on working without their connection, and no list has them then.
	r = f.run(t, "", "connections", "rm", "c_1")
	contains(t, "rm", r.out, "Removed.\n", "2 links to files there still work, the last one until 4 January 2027, 10:30. They are off the list too.")
	f.services.links = f.services.links[1:]
	r = f.run(t, "", "connections", "rm", "c_1")
	contains(t, "rm", r.out, "1 link to a file there still works until 4 January 2027, 10:29. It is off the list too.")
}
