package vaults

import (
	"maps"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/cryptomator"
	"github.com/dogukanveziroglu/filebridge/internal/cryptomator/testvault"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The queue can tidy another operation after the scan has seen its name, before it can ask for its contents.
func TestEraseWhileAnotherOperationEnds(t *testing.T) {
	for _, test := range []struct {
		name  string
		scans int
		code  wire.Code
	}{
		{"empty", 4, ""}, // each search looks at all folders twice, and the second one comes once the places are out of reach
		{"another entry", 5, ""},
		{"incomplete on retry", 2, wire.CodeRemoteError},
		{"incomplete in the same batch", 1, wire.CodeRemoteError},
		{"still missing", mostRounds, wire.CodeRemoteError},
		{"unseen", 1, wire.CodeRemoteError},
		{"not read to its end", 4, ""}, // a file has gone right then
		{"foreign file", 4, wire.CodeCannotErase},
		{"different folder", 4, wire.CodeChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			v, w, table := withThings(t, map[string]string{"goes": "folder", "goes/file": "file a", "stays": "file s"})
			f, err := v.Folder("goes")
			must(t, err)
			place, err := f.Path()
			must(t, err)
			entry := stored(t, v, "", "goes")
			twin, err := testvault.Entry(v.Root(), "twin")
			must(t, err)
			trash, err := table.TrashFolder(ctx, in(""), operation)
			must(t, err)
			must(t, table.Move(ctx, queue.Move{Item: anItem, Connection: "c_vault", From: "goes", To: trash + "/goes", Kind: wire.Folder}))
			// The operation that disappears comes first in the list. Its absence must not hide a later incomplete answer.
			other, err := table.TrashFolder(ctx, in(""), "2027-01-02_030404_mnopqrstuvwx")
			must(t, err)
			scans, unread, before := 0, 0, maps.Clone(w.tree)
			w.before = func(_ int, call string) error {
				if call == "list "+other {
					switch test.name {
					case "still missing":
						return notThere(other)
					case "not read to its end":
						if unread++; unread < 3 {
							return wire.Errorf(wire.CodeRemoteError, "cannot finish reading it")
						}
					case "unseen":
						return wire.Errorf(wire.CodeRemoteError, "%w", wire.Unseen("not shown"))
					}
				}
				return nil
			}
			table.below = eraseLists{w, func(at wire.Location, l *wire.Listing) {
				switch at.Path {
				case base:
					scans++
					if scans == 2 && test.name == "another entry" {
						w.put(twin, nil)
						w.put(twin+"/"+cryptomator.DirFile, []byte(f.ID()))
					}
				case base + "/" + names.Trash:
					if scans == 1 && test.name != "still missing" && test.name != "unseen" && test.name != "not read to its end" {
						table.Tidy(ctx, in(other))
						switch test.name {
						case "foreign file":
							w.tree[place+"/notes.txt"] = []byte("keep")
						case "different folder":
							w.tree[trash+"/"+entry+"/"+cryptomator.DirFile] = []byte(v.Vault.NewFolder().ID())
						}
						before = maps.Clone(w.tree)
					}
					if scans == 2 && test.name == "incomplete on retry" {
						l.Complete = false
					}
				case base + "/" + trash:
					if scans == 1 && test.name == "incomplete in the same batch" {
						l.Complete = false
					}
				}
			}}
			ends, err := erases(table, trash, false, queue.Erased{ID: anItem, Name: "goes", Kind: wire.Folder})
			if scans != test.scans || err != nil || len(ends) != 1 {
				t.Fatalf("%d scans, ends %v, %v", scans, ends, err)
			}
			if test.code != "" {
				isLeft := maps.EqualFunc(w.tree, before, func(a, b []byte) bool { return string(a) == string(b) })
				if !isLeft || wire.CodeOf(ends["goes"]) != test.code {
					t.Fatalf("the same as before: %t, ends %v, want %s", isLeft, ends, test.code)
				}
				return
			}
			must(t, ends["goes"])
			want := map[string]string{"stays": "file s"}
			if test.name == "another entry" {
				want["twin"], want["twin/file"] = "folder", "file a"
			}
			if got := seen(t, w.tree, v); !maps.Equal(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}
