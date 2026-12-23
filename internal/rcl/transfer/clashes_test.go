package transfer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Two of our own calls want the same name at the same moment. Both see that it is free, and most servers
// replace what the first one has put there.
func TestMovesToOneNameAtOnce(t *testing.T) {
	t.Parallel()
	test := func(t *testing.T, to *target, rounds int, kinds ...string) {
		folder(t, to.root, "new")
		files, source := New(runtime), localDisk(t)
		source.write("copy", "copy")
		for _, kind := range kinds {
			for i := range rounds {
				one, two := fmt.Sprintf("%s%d", kind, i), fmt.Sprintf("%s%d", kind, i)
				first := func() error { return files.Move(t.Context(), newMove(to, "a/"+one, "new/"+one, wire.File)) }
				folder(t, to.root, "a")
				folder(t, to.root, "b")
				switch kind {
				case "link":
					link(t, to.root, "a/"+one, "from-a")
					link(t, to.root, "b/"+two, "from-b")
				case "case":
					two = strings.ToUpper(two)
					fallthrough
				case "file":
					to.write("a/"+one, "from a")
					to.write("b/"+two, "from b")
				case "copy":
					to.write("b/"+two, "from b")
					u := newUpload(t, files, source.at("copy"), to.at("new/"+one))
					r, err := files.Upload(t.Context(), u, ignore)
					if err != nil {
						t.Fatal(err)
					}
					first = func() error { return files.Commit(t.Context(), u, r) }
				}
				before := len(tree(t, to.root))
				var results [2]error
				var both sync.WaitGroup
				both.Go(func() { results[0] = first() })
				both.Go(func() { results[1] = files.Move(t.Context(), newMove(to, "b/"+two, "new/"+two, wire.File)) })
				both.Wait()
				if after := len(tree(t, to.root)); after != before {
					t.Fatalf("%s: something is lost; the answers are %v and %v", one, results[0], results[1])
				}
				if kind != "case" && (results[0] == nil) == (results[1] == nil) {
					t.Errorf("%s: the answers are %v and %v", one, results[0], results[1])
				}
			}
		}
	}
	everyDisk(t, func(t *testing.T, to *target) {
		switch kind := t.Name()[strings.LastIndex(t.Name(), "/")+1:]; kind {
		case "webdav": // rclone waits between its requests
			test(t, to, 10, "file", "copy")
		case "ftp": // see TestMoveLinks
			test(t, to, 40, "file", "copy")
		case "smb":
			test(t, to, 40, "file", "copy", "link", "case")
		default:
			test(t, to, 40, "file", "copy", "link")
		}
	})
	t.Run("ftp that ignores case", func(t *testing.T) {
		t.Parallel()
		test(t, ftpServer(t, ftpConfig{ignoresCase: true}), 40, "case")
	})
}

// A call that nobody waits for any more can still rename, so the name stays reserved until its end.
func TestMoveWaitsForTheName(t *testing.T) {
	t.Parallel()
	started, wait := make(chan bool), make(chan bool)
	release := sync.OnceFunc(func() { close(wait) })
	to, server := sftpServer(t, testssh.Config{OnCommand: func(method, from, _ string, do func() error) error {
		if method == "Rename" && from == "/a" {
			started <- true
			<-wait
		}
		return do()
	}})
	t.Cleanup(release)
	server.WriteFile("/a", "A")
	server.WriteFile("/b", "B")
	files := New(runtime)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	wantUnclear(t, files.Move(ctx, newMove(to, "a", "new", wire.File)))
	short, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	m := newMove(to, "b", "New", wire.File) // some servers would take that for the same
	if err := files.Move(short, m); !errors.Is(err, queue.ErrAtWork) {
		t.Errorf("the same name: %v", err)
	}
	if err := files.Move(t.Context(), newMove(to, "b", "other", wire.File)); err != nil {
		t.Errorf("another name: %v", err)
	}
	release()
	m.From, m.To = "other", "new"
	if err := files.Move(t.Context(), m); err != queue.ErrExists {
		t.Errorf("got error %v, want ErrExists", err)
	}
	files.mu.Lock()
	defer files.mu.Unlock()
	if len(files.items) != 0 {
		t.Errorf("%d names or moves are remembered", len(files.items))
	}
}

// Links with the same name are common, such as "current" in the folders of several programs. At their
// new place they lead nowhere, and then OpenSSH says that there is nothing.
func TestMoveLinksOneAfterTheOther(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil), "smb": smbShare(t, "data", nil)} {
		files := New(runtime)
		folder(t, to.root, "links")
		folder(t, to.root, "other")
		for _, app := range []string{"app1", "app2"} {
			to.write(app+"/"+app+"-v1/x", "X")
			link(t, to.root, app+"/current", app+"-v1")
		}
		link(t, to.root, "app2/latest", "app2-v1")
		link(t, to.root, "other/latest", "app1-v1")
		move := func(from, place string, want error) {
			t.Helper()
			if err := files.Move(t.Context(), newMove(to, from, place, wire.Link)); err != want {
				t.Errorf("%s, %s to %s: got error %v, want %v", name, from, place, err, want)
			}
		}
		move("app1/current", "links/current", nil)
		move("app2/current", "links/current", queue.ErrExists)
		// Now another folder has the name of the one that was read a moment ago.
		move("links", "links-old", nil)
		move("other", "links", nil)
		move("app2/latest", "links/latest", queue.ErrExists)
		got := tree(t, to.root)
		if got["links-old/current"] != "-> app1-v1" || got["app2/current"] != "-> app2-v1" ||
			got["links/latest"] != "-> app1-v1" || got["app2/latest"] != "-> app2-v1" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A copy that gets the name of a link that leads nowhere would end where the link leads to.
func TestCopyKeepsDeadLinks(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", "A")
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil), "smb": smbShare(t, "data", nil)} {
		files := New(runtime)
		link(t, to.root, "before", "nowhere")
		_, err := files.Upload(t.Context(), newUpload(t, files, source.at("a"), to.at("before")), ignore)
		if name != "local" && err != queue.ErrExists { // where Commit finds it
			t.Errorf("%s: got error %v, want ErrExists", name, err)
		}
		u := newUpload(t, files, source.at("a"), to.at("late"))
		r, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		link(t, to.root, "late", "nowhere")
		if err := files.Commit(t.Context(), u, r); err != queue.ErrExists {
			t.Errorf("%s: got error %v, want ErrExists", name, err)
		}
		got := tree(t, to.root)
		if got["before"] != "-> nowhere" || got["late"] != "-> nowhere" || got["nowhere"] != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The same for two links that were deleted one after the other and are put back.
func TestRestoreLinksOneAfterTheOther(t *testing.T) {
	t.Parallel()
	for name, to := range map[string]*target{"local": localDisk(t), "openssh": openSSH(t, nil), "smb": smbShare(t, "data", nil)} {
		files := New(runtime)
		folder(t, to.root, "docs")
		for _, operation := range []string{"op1", "op2"} {
			link(t, to.root, "docs/current", "releases/"+operation)
			trash, err := files.TrashFolder(t.Context(), to.at("docs"), operation)
			if err == nil {
				err = files.Move(t.Context(), newMove(to, "docs/current", trash+"/current", wire.Link))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		for i, want := range []error{nil, queue.ErrExists} {
			from := fmt.Sprintf("docs/.filebridge-trash/op%d/current", i+1)
			if err := files.Move(t.Context(), newMove(to, from, "docs/current", wire.Link)); err != want {
				t.Errorf("%s, %s: got error %v, want %v", name, from, err, want)
			}
		}
		got := tree(t, to.root)
		if got["docs/current"] != "-> releases/op1" || got["docs/.filebridge-trash/op2/current"] != "-> releases/op2" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Another program makes a file with the new spelling right before the rename, on a disk that tells the
// two names apart.
func TestMoveChangesTheSpellingAndReplacesNothing(t *testing.T) {
	t.Parallel()
	to := localDisk(t)
	to.write("a", "A")
	if _, ignoresCase := to.read("A"); ignoresCase {
		t.Skip("this disk ignores case")
	}
	files := New(runtime)
	for i := range 3000 {
		from, place := fmt.Sprintf("new%d/Photo", i), fmt.Sprintf("new%d/photo", i)
		to.write(from, "photo")
		made := make(chan bool)
		go func() {
			time.Sleep(time.Duration(i%50) * 2 * time.Microsecond) // they meet at another point each time
			f, err := os.OpenFile(filepath.Join(to.root, place), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err == nil {
				_, err = f.WriteString("other")
				err = errors.Join(err, f.Close())
			}
			made <- err == nil
		}()
		err := files.Move(t.Context(), newMove(to, from, place, wire.File))
		if !<-made {
			if err != nil {
				t.Fatalf("round %d: %v", i, err)
			}
			continue
		}
		if err != queue.ErrExists {
			t.Fatalf("round %d: got error %v, want ErrExists", i, err)
		}
		to.wantFile(t, from, "photo")
		to.wantFile(t, place, "other")
	}
}

func TestIsAlike(t *testing.T) {
	for a, b := range map[string]string{
		"a.txt": "A.TXT", "Straße": "STRASSE", "caf\u00e9": "Cafe\u0301", "ΣΑΣ": "σας", "ﬁle": "File",
	} {
		if !isAlike(a, b) || !isAlike(b, a) {
			t.Errorf("%q and %q are different", a, b)
		}
	}
	for a, b := range map[string]string{"a": "b", "o": "ö", "a.txt": "a"} {
		if isAlike(a, b) {
			t.Errorf("%q and %q are alike", a, b)
		}
	}
}
