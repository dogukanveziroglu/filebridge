package imports

import (
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// rclone writes the folders of this computer as Windows does. In the built-in connection they are below a drive, with slashes.
func TestFoldersOfWindows(t *testing.T) {
	w, _ := withRclone(t)
	i := w.fromRclone(`[docs]
type = alias
remote = C:\Users\me\docs
[long]
type = alias
remote = \\?\D:\a
[drive]
type = alias
remote = d:\
[slashes]
type = crypt
remote = C:/Users/me/vault/
password = PASS
[sides]
type = combine
upstreams = "one=C:\a b" two=disk:E:\c
[all]
type = union
upstreams = C:\one:ro "D:\two three"
[disk]
type = local
[share]
type = alias
remote = \\server\share\x
[beside]
type = alias
remote = C:docs
[server]
type = alias
remote = nas:photos\2026
` + nasServer)
	for key, want := range map[string][]string{
		"docs": {"C:/Users/me/docs"}, "long": {"D:/a"}, "drive": {"D:"}, "slashes": {"C:/Users/me/vault"}, "sides": {"C:/a b", "E:/c"}, "all": {"C:/one", "D:/two three"},
	} {
		e := entryNamed(t, i, key)
		var got []string
		for _, on := range e.BuildsOn {
			if on.Entry == "" {
				got = append(got, on.Path)
			}
		}
		if e.State == wire.ImportBlocked || !slices.Equal(got, want) {
			t.Errorf("%s is built on %q, want %q: %+v", key, got, want, e.Notes)
		}
	}
	if on := entryNamed(t, i, "server").BuildsOn; len(on) != 1 || on[0].Path != "photos/2026" { // rclone takes it for a slash there too
		t.Errorf("a folder at a server: %+v", on)
	}
	for key, text := range map[string]string{"share": "on no drive of this computer", "beside": "where rclone runs"} {
		e := entryNamed(t, i, key)
		if e.State != wire.ImportBlocked || !slices.ContainsFunc(e.Notes, func(n wire.ImportNote) bool { return strings.Contains(n.Message, text) }) {
			t.Errorf("%s: %+v, want a note with %q", key, e, text)
		}
	}
	all, err := w.take(i, wire.ChosenEntry{Key: "docs"})
	if err != nil || len(all) != 1 || all["docs"].BuildsOn[0].Path != "C:/Users/me/docs" {
		t.Errorf("took over %+v, %v", all, err)
	}
}
