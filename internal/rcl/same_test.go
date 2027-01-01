package rcl

import "testing"

func TestFTPFolderID(t *testing.T) {
	// ProFTPD 1.3.9, with docs/in/up pointing to "..". The second listing is of docs/in/up/in/up.
	docs := ftpFolderID([]string{"type=cdir;unique=51U12;UNIX.mode=0700; ."}, "")
	if docs != "51U12" {
		t.Fatalf("docs has identity %q", docs)
	}
	const link = "type=OS.unix=symlink;unique=51U12;UNIX.mode=0777; "
	if got := ftpFolderID([]string{link + ".", "type=pdir;unique=51U14; .."}, docs); got != docs {
		t.Errorf("the second time through up: got %q, want %q", got, docs)
	}
	for _, line := range []string{
		link + "..", link + "up", "type=OS.unix=symlink; .", "type=OS.unix=symlink;unique=51u12; .", "type=file;unique=51U12; .",
	} {
		if got := ftpFolderID([]string{line}, docs); got != "" {
			t.Errorf("%q gave an identity %q", line, got)
		}
	}
	if got := ftpFolderID([]string{link + "."}, ""); got != "" {
		t.Errorf("a link alone gave an identity %q", got)
	}
	if got := ftpFolderID([]string{"type=OS.unix=symlink;unique=other; .", link + "."}, docs); got != "" {
		t.Errorf("two different identities for the same name gave %q", got)
	}
	if got := ftpFolderID([]string{link + ".", "type=cdir;unique=another; folder"}, docs); got != "another" {
		t.Errorf("lost the folder's own identity: %q", got)
	}
}
