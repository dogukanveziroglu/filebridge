package rcl

import (
	"slices"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What a drive says about its files gets the paths of the built-in connection, in a list, a warning and an error. What has them already stays.
func TestTextsOfADrive(t *testing.T) {
	r := &Runtime{drives: noDrives{}}
	place, err := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: "c:/Users/me"})
	if err != nil {
		t.Fatal(err)
	}
	other, _ := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: "D:/x.txt"})
	server, _ := r.OnDrive(wire.Location{Connection: "c_nas", Path: "Users/x"})
	for text, want := range map[string]string{
		`"Users/me/a.txt" is a file`:                    `"c:/Users/me/a.txt" is a file`,
		`"c:/Users/me/a.txt" is not "x.txt"`:            `"c:/Users/me/a.txt" is not "D:/x.txt"`,
		`open \\?\C:\Users\me\a.txt: Access is denied.`: `open C:/Users/me/a.txt: Access is denied.`,
		`nobody knows Users or x.txt`:                   `nobody knows Users or x.txt`,
	} {
		if got := place.Text(text, server, other); got != want {
			t.Errorf("%s\nis   %s\nwant %s", text, got, want)
		}
		if got := server.Text(text); got != text {
			t.Errorf("about a server: %s is %s", text, got)
		}
	}
	// Two drives often have folders with the same names.
	one, _ := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: "C:/Users/me/a.txt"})
	two, _ := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: "D:/Users/old/b.txt"})
	same, _ := r.OnDrive(wire.Location{Connection: wire.LocalID, Path: "D:/Users/me/a.txt"})
	for text, want := range map[string]string{
		`"Users/me/a.txt" or "Users/old/b.txt"`: `"C:/Users/me/a.txt" or "D:/Users/old/b.txt"`,
		`"Users/me/x" or "Users/old/x"`:         `"C:/Users/me/x" or "D:/Users/old/x"`,
	} {
		if got, other := one.Text(text, two), two.Text(text, one); got != want || other != want {
			t.Errorf("%s is %s and %s, want %s", text, got, other, want)
		}
	}
	if got, other := one.Text(`"Users/me/a.txt"`, same), same.Text(`"Users/me/a.txt"`, one); got != `"C:/Users/me/a.txt"` || other != `"D:/Users/me/a.txt"` {
		t.Errorf("one path on two drives is %s and %s", got, other)
	}
	listing := place.Listing(wire.Listing{Entries: []wire.Entry{{Name: "a", Path: "Users/me/a", Kind: wire.File}}, Warnings: []string{`"Users/me/b" was left out`}, Lost: `"Users/me/b" was left out`})
	if listing.Entries[0].Path != "c:/Users/me/a" || !slices.Equal(listing.Warnings, []string{`"c:/Users/me/b" was left out`}) || listing.Lost != listing.Warnings[0] {
		t.Errorf("got %+v", listing)
	}
	was := wire.Errorf(wire.CodeNotAFolder, `"x.txt" is a file`)
	if err := server.Error(was, other); wire.CodeOf(err) != wire.CodeNotAFolder || err.Error() != `not_a_folder: "D:/x.txt" is a file` {
		t.Errorf("got %v", err)
	}
	if err := server.Error(nil, other); err != nil {
		t.Errorf("no error became %v", err)
	}
}

// noDrives are drives of which nobody asks more than what a path says.
type noDrives struct{ Drives }
