package nfsfront

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Finder shows the last part of the path as the name of the disk. A random word stood there.
func TestNameOfTheDiskInFinder(t *testing.T) {
	for name, want := range map[string]string{
		"NAS": "/WORD/NAS", "Büro (2)": "/WORD/Büro (2)", "a:b, c/d <e>": "/WORD/a-b- c-d -e-", "写真": "/WORD/写真", "": "/WORD", " .. ": "/WORD", "\n": "/WORD/-",
		"👩\u200d💻 100%": "/WORD/👩\u200d💻 100-", strings.Repeat("ü", 200): "/WORD/" + strings.Repeat("ü", 127),
	} {
		if got := exportPath("WORD", name); got != want {
			t.Errorf("%q is %q, and not %q", name, got, want)
		}
	}
	all := []line{
		{kind: "nfs", from: "</private/tmp/filebridge-7-1/nfs>:/WORD2/B\u00fcro", isOurs: true},
		{kind: "nfs", from: "</private/tmp/filebridge-7-1/nfs>:/WORD/Bu\u0308ro", isOurs: true},
	}
	for from, want := range map[string]int{
		"</private/tmp/filebridge-7-1/nfs>:/WORD/B\u00fcro": 1, "</private/tmp/filebridge-7-1/nfs>:/WORD2/B\u00fcro": 0, "</private/tmp/filebridge-7-2/nfs>:/WORD/B\u00fcro": -1, "</private/tmp/filebridge-7-1/nfs>:/OTHER": -1,
	} {
		if got := indexOf(all, from); got != want {
			t.Errorf("%q is the mount %d, and not %d", from, got, want)
		}
	}
}

func TestFilesAndFolders(t *testing.T) {
	v := newMemory("docs/a.txt", "b.txt")
	m := mounted(t, v)
	folder, file := m.must("docs"), m.must("docs/a.txt")
	at := *v.files["docs/a.txt"].node.MTime
	want := nfs3.Attr{Type: nfs3.Regular, Mode: 0o600, Links: 1, UID: ours.UID, GID: m.gid, Size: 21, Used: 512, FileSystem: m.system,
		FileID: file.Attr.FileID, ATime: at, MTime: at, CTime: at}
	if *file.Attr != want || *m.stat(file.Handle) != want {
		t.Errorf("the file is %+v, and then %+v", *file.Attr, *m.stat(file.Handle))
	}
	if a := m.stat(folder.Handle); a.Type != nfs3.Directory || a.Mode != 0o750 || a.UID != folderOwner || a.FileID == file.Attr.FileID || *a != *folder.Attr {
		t.Errorf("the folder is %+v, and was %+v", a, folder.Attr)
	}
	if a := m.stat(m.top); a.Type != nfs3.Directory || a.FileID != 1 || a.MTime.Unix() != 0 {
		t.Errorf("the folder of the volume is %+v", a)
	}
	if up := m.must("docs/.."); up.Handle != m.top {
		t.Error("the folder above is another one")
	}
	if up := m.must(".."); up.Handle != m.top {
		t.Error("something is above the folder of the volume")
	}
	if is := m.must("docs/."); is.Handle != folder.Handle {
		t.Error("the folder itself is another one")
	}
	r, err := m.handler.Read(t.Context(), file.Handle, 0, mostRead)
	if err != nil || string(r.Data) != "content of docs/a.txt" || !r.IsEnd || *r.Attr != want {
		t.Errorf("the content is %q, %+v, %v", r.Data, r.Attr, err)
	}
	if r, err = m.handler.Read(t.Context(), file.Handle, 8, 2); err != nil || string(r.Data) != "of" || r.IsEnd {
		t.Errorf("the middle is %q, %v, %v", r.Data, r.IsEnd, err)
	}
	_, err = m.read(file.Handle, 21, 10)
	m.want("a read behind the end", err, nfs3.ErrStale)

	_, err = m.find("nothing")
	m.want("a name that is not there", err, nfs3.ErrNoEnt)
	_, err = m.find("b.txt/x")
	m.want("a name in a file", err, nfs3.ErrNotDir)
	_, err = m.read(folder.Handle, 0, 1)
	m.want("a read of a folder", err, nfs3.ErrIsDir)
	_, err = m.names(file.Handle, false, 10)
	m.want("a list of a file", err, nfs3.ErrNotDir)
	_, _, err = m.handler.ReadLink(t.Context(), file.Handle)
	m.want("a link", err, nfs3.ErrInval)
	_, err = m.handler.Remove(t.Context(), folder.Handle, "a.txt")
	m.want("a deletion", err, nfs3.ErrROFS)

	info, err := m.handler.FSInfo(t.Context(), m.top)
	if err != nil || info.MostRead != mostRead || info.HasHardLinks || info.HasSymlinks {
		t.Errorf("%+v, %v", info, err)
	}
	if conf, err := m.handler.PathConf(t.Context(), m.top); err != nil || conf.IgnoresCase || !conf.KeepsCase || conf.LongestName != 1023 {
		t.Errorf("%+v, %v", conf, err)
	}
}

func TestSpace(t *testing.T) {
	number := func(n int64) *int64 { return &n }
	for _, test := range []struct {
		space       wire.Space
		total, free uint64
	}{
		{wire.Space{}, 1 << 50, 1 << 50},
		{wire.Space{Total: number(100), Free: number(30)}, 100, 30},
		{wire.Space{Total: number(100)}, 100, 100},
		{wire.Space{Free: number(1 << 60)}, 1 << 60, 1 << 60},
		{wire.Space{Total: number(100), Free: number(300)}, 100, 100},
		{wire.Space{Total: number(-1), Free: number(-1)}, 0, 0},
	} {
		v := newMemory()
		v.space = test.space
		m := mounted(t, v)
		if s, err := m.handler.FSStat(t.Context(), m.top); err != nil || s.TotalBytes != test.total || s.FreeBytes != test.free || s.AvailableBytes != test.free {
			t.Errorf("%+v, %v", s, err)
		}
	}
}

// The kernel asks for the mount as root, and only this user and root can come to the server.
func TestWhoMayMount(t *testing.T) {
	is, path := NewHandler(newMemory("a.txt"), volume.Mount{Volume: "v_test", Name: "B\u00fcro"})
	h := is.(*handler)
	defer h.Close()
	word := strings.TrimSuffix(path, "/B\u00fcro")
	if len(word) < 20 || word == path {
		t.Fatalf("the path is %q", path)
	}
	for _, other := range []string{"", "/", "/B\u00fcro", word, word + "/", word + "/other", word[:len(word)-1] + "/B\u00fcro", path + "/", strings.ToLower(word) + "/B\u00fcro"} {
		if root, err := h.Mount(t.Context(), ours, other); root != "" || err != nfs3.ErrAcces {
			t.Errorf("%q: %q, %v", other, root, err)
		}
	}
	for what, by := range map[string]*nfs3.Caller{"another user": {UID: ours.UID + 1}, "somebody without a name": nil} {
		if root, err := h.Mount(t.Context(), by, path); root != "" || err != nfs3.ErrAcces {
			t.Errorf("%s: %q, %v", what, root, err)
		}
	}
	for what, by := range map[string]*nfs3.Caller{"the user": ours, "the kernel": {Groups: []uint32{0}}} {
		if root, err := h.Mount(t.Context(), by, path); root != h.root.handle || err != nil {
			t.Errorf("%s: %q, %v", what, root, err)
		}
	}
	h.Close()
	if root, err := h.Mount(t.Context(), ours, path); root != "" || err == nil {
		t.Errorf("after the end: %q, %v", root, err)
	}
}

func TestWhoMayRead(t *testing.T) {
	m := mounted(t, newMemory("docs/a.txt"))
	const all = nfs3.AccessRead | nfs3.AccessLookup | nfs3.AccessModify | nfs3.AccessExtend | nfs3.AccessDelete | nfs3.AccessExecute
	for path, want := range map[string]nfs3.Access{"docs": nfs3.AccessRead | nfs3.AccessLookup, "docs/a.txt": nfs3.AccessRead} {
		h := m.must(path).Handle
		may, attr, err := m.handler.Access(t.Context(), ours, h, all)
		if may != want || err != nil {
			t.Errorf("%s: %x, %v", path, may, err)
		}
		if isFolder := path == "docs"; (attr != nil) != isFolder { // see Access and mayEnter
			t.Errorf("%s: the attributes are %+v", path, attr)
		}
		for _, by := range []*nfs3.Caller{nil, {UID: ours.UID + 1, Groups: []uint32{0}}} {
			if may, _, err := m.handler.Access(t.Context(), by, h, all); may != 0 || err != nil {
				t.Errorf("%s: another user may %x, %v", path, may, err)
			}
		}
		// Finder has a program of root look at the path of a folder. That may go through folders, and neither list one nor read a file.
		want := map[string]nfs3.Access{"docs": nfs3.AccessLookup}[path]
		if may, attr, err := m.handler.Access(t.Context(), &nfs3.Caller{}, h, all); may != want || attr != nil || err != nil {
			t.Errorf("%s: root may %x, with %+v, %v", path, may, attr, err)
		}
	}
}

func TestErrorsThatProgramsSee(t *testing.T) {
	for _, test := range []struct {
		err  error
		want nfs3.Status
	}{
		{wire.Errorf(wire.CodePathNotFound, "x"), nfs3.ErrNoEnt},
		{wire.Errorf(wire.CodeNotAFolder, "x"), nfs3.ErrNotDir},
		{wire.Errorf(wire.CodeRemoteDenied, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodeBadRequest, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodeRemoteAuthFailed, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodeTrustRequired, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodeWrongPassword, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodePathNotFound, "x: %w", syscall.ENAMETOOLONG), nfs3.ErrNameTooLong},
		{wire.Errorf(wire.CodeStoreLocked, "x"), nfs3.ErrAcces},
		{wire.Errorf(wire.CodeRemoteUnreachable, "x"), hostDown},
		{wire.Errorf(wire.CodeRemoteTimeout, "x"), hostDown},
		{wire.Errorf(wire.CodeChanged, "x"), nfs3.ErrStale},
		{fmt.Errorf("a: %w", volume.ErrLeadsBack), tooManyLinks},
		{fmt.Errorf("a: %w", volume.ErrTooLarge), nfs3.ErrFBig},
		{wire.Errorf(wire.CodeEngineStopping, "x"), notConnected},
		{context.Canceled, notConnected},
		{wire.Errorf(wire.CodeRemoteError, "x"), nfs3.ErrIO},
		{errors.New("x"), nfs3.ErrIO},
		{fmt.Errorf("a: %w", nfs3.ErrJukebox), nfs3.ErrJukebox},
	} {
		if got := statusOf(test.err); got != test.want {
			t.Errorf("%v: got %v", test.err, got)
		}
		if errors.Is(test.err, nfs3.ErrJukebox) || errors.Is(test.err, context.Canceled) {
			continue
		}
		v := newMemory("folder/a.txt")
		m := mounted(t, v)
		folder, file := m.must("folder"), m.must("folder/a.txt")
		for _, question := range []string{"look folder", "look folder/b", "list folder", "open folder/a.txt"} {
			v.fail(question, test.err)
		}
		// Whoever has only a handle looks for the name again, and hears then that there is none.
		want := test.want
		if want == nfs3.ErrNoEnt {
			want = nfs3.ErrStale
		}
		_, err := m.handler.Lookup(t.Context(), folder.Handle, "b")
		m.want("a look", err, test.want)
		_, err = m.handler.GetAttr(t.Context(), folder.Handle)
		m.want("the attributes", err, want)
		_, err = m.names(folder.Handle, true, 10)
		m.want("a list", err, want)
		_, err = m.read(file.Handle, 0, 10)
		m.want("a read", err, want)
	}
}

// The client gives up what has no answer at all, and with it perhaps the whole mount. So it is told to ask again, once, and gets what has come meanwhile.
func TestPatience(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory("docs/a.txt")
		m := mounted(t, v)
		docs, file := m.must("docs").Handle, m.must("docs/a.txt").Handle
		calls := map[string]func() error{
			"look docs/new":    func() error { _, err := m.handler.Lookup(t.Context(), docs, "new"); return err },
			"look docs":        func() error { _, err := m.handler.GetAttr(t.Context(), docs); return err },
			"list docs":        func() error { _, err := m.handler.ReadDir(t.Context(), docs, 0, nfs3.Verifier{}, true, 10); return err },
			"open docs/a.txt":  func() error { _, err := m.read(file, 0, 10); return err },
			"read docs/a.txt":  func() error { _, err := m.read(file, 0, 11); return err },
			"look docs/a.txt":  func() error { _, err := m.handler.Lookup(t.Context(), docs, "a.txt"); return err },
			"look docs/a.txt ": func() error { _, err := m.handler.GetAttr(t.Context(), file); return err },
		}
		for question, call := range calls {
			time.Sleep(time.Hour) // nothing is known any more
			question = strings.TrimSpace(question)
			release := v.hold(question)
			before := v.count(question)
			for _, want := range []error{nfs3.ErrJukebox, hostDown} {
				began := time.Now()
				m.want(question, call(), want)
				if took := time.Since(began); took > patience {
					t.Errorf("%s: an answer after %v", question, took)
				}
				time.Sleep(4 * time.Second) // as the client does
			}
			if n := v.count(question) - before; n != 1 {
				t.Errorf("%s: the core was asked %d times", question, n)
			}
			release()
			want := error(nil)
			if question == "look docs/new" {
				want = nfs3.ErrNoEnt
			}
			m.want(question, call(), want)

			// An error is no reason to begin anew: nobody would ever hear it.
			time.Sleep(time.Hour)
			release = v.hold(question)
			v.fail(question, wire.Errorf(wire.CodeRemoteUnreachable, "x"))
			m.want(question, call(), nfs3.ErrJukebox)
			release()
			synctest.Wait()
			v.fail(question, nil)
			time.Sleep(4 * time.Second)
			before = v.count(question)
			m.want(question+" has failed", call(), hostDown)
			if n := v.count(question); n != before {
				t.Errorf("%s: the core was asked again", question)
			}
			m.want(question+" after its error", call(), want)
		}
	})(t)
}

func TestClose(t *testing.T) {
	v := newMemory("a.txt", "b.txt")
	m := mounted(t, v)
	file, other := m.must("a.txt").Handle, m.must("b.txt").Handle
	if _, err := m.read(file, 0, 10); err != nil {
		t.Fatal(err)
	}
	defer v.hold("open b.txt")()
	ended := make(chan error)
	go func() { _, err := m.read(other, 0, 10); ended <- err }()
	for v.count("open b.txt") == 0 {
		time.Sleep(time.Millisecond)
	}
	m.handler.Close()
	m.want("a read that waits", <-ended, notConnected)
	_, err := m.read(file, 0, 10)
	m.want("a read after the end", err, notConnected)
	_, err = m.handler.GetAttr(t.Context(), m.top)
	m.want("the folder after the end", err, notConnected)
	if v.openFiles() != 0 {
		t.Errorf("%d files are open", v.openFiles())
	}
}

// A server that needs half a minute for each open: the client is told to ask again, and the answer is there then.
func TestSlowServerAndAnEmptyFile(t *testing.T) {
	inBubble(func(t *testing.T) {
		v := newMemory()
		v.put("empty", "")
		m := mounted(t, v)
		file := m.must("empty").Handle
		release := v.hold("open empty")
		time.AfterFunc(patience+2*time.Second, release)
		access := func() error { _, _, err := m.handler.Access(t.Context(), ours, file, nfs3.AccessRead); return err }
		m.want("the first time", access(), nfs3.ErrJukebox)
		time.Sleep(4 * time.Second)
		defer v.hold("open empty")()
		m.want("the second time", access(), nil)
		if n := v.count("open empty"); n != 1 {
			t.Errorf("it was opened %d times", n)
		}
	})(t)
}
