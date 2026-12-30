package transfer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	system "runtime"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
)

// The contents in these tests. All have another size than the new file, except for damaged.
const (
	theOld    = "the old file"
	theNew    = "this is the new file"
	theirText = "what somebody else has written meanwhile"
	damaged   = "this is a broken one"
)

// scene is a folder of its own at a target, with an old file and an upload that shall get its name.
type scene struct {
	to     *target
	folder string
	files  *Files
	u      queue.Upload
	r      queue.Receipt
	old    queue.Old
	// seals is the password of the folder, if it is an encrypted one. What its tests see is as it was before.
	seals password
}

func newScene(t testing.TB, to *target) *scene { return newSceneIn(t, to, 0) }

func newSceneIn(t testing.TB, to *target, seals password) *scene {
	t.Helper()
	source := localDisk(t)
	source.write("a.txt", theNew)
	s := &scene{to: to, folder: fmt.Sprintf("docs%d", number.Add(1)), files: New(runtime), seals: seals}
	s.putOld(t, "a.txt")
	s.u = newUpload(t, s.files, source.at("a.txt"), to.at(s.folder+"/a.txt"))
	s.u.Replaces = true
	if seals != 0 {
		s.u.Turn = turn(0, seals)
	}
	seen, err := s.files.Look(t.Context(), s.u.Target)
	if err != nil {
		t.Fatal(err)
	}
	trash, err := s.files.TrashFolder(t.Context(), to.at(s.folder), "op1")
	if err != nil {
		t.Fatal(err)
	}
	s.old = queue.Old{Place: trash + "/a.txt", Seen: &seen}
	if s.r, err = s.files.Upload(t.Context(), s.u, ignore); err != nil {
		t.Fatal(err)
	}
	return s
}

// write writes a file in the folder.
func (s *scene) write(name, content string) { s.to.write(s.folder+"/"+name, s.stored(content)) }

// stored returns what the server has of a file with this content.
func (s *scene) stored(content string) string {
	if s.seals == 0 {
		return content
	}
	return string(s.seals.seal([]byte(content), []byte(text(24))))
}

func (s *scene) onDisk(name string) string {
	return filepath.Join(s.to.root, s.folder, filepath.FromSlash(name))
}

// putOld writes the old file. It looks the same wherever it is.
func (s *scene) putOld(t testing.TB, name string) {
	t.Helper()
	s.write(name, theOld)
	then := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(s.onDisk(name), then, then); err != nil {
		t.Fatal(err)
	}
}

// temp and place are the names of the temporary file and of the place in the trash.
func (s *scene) temp() string  { return strings.TrimPrefix(partial(s.u), s.folder+"/") }
func (s *scene) place() string { return strings.TrimPrefix(s.old.Place, s.folder+"/") }

// restart forgets everything that the engine keeps in memory.
func (s *scene) restart() {
	files := New(runtime)
	files.looksAfter, s.files = s.files.looksAfter, files
}

// wait lets the time pass in which a rename without an answer can still happen.
func (s *scene) wait() { s.later(time.Hour) }

// later lets some time pass in which the server answers. No call may be at work.
func (s *scene) later(d time.Duration) {
	ago := func(since *time.Time) {
		if since.IsZero() {
			*since = time.Now()
		}
		*since = since.Add(-d)
	}
	since := s.files.heard[s.to.id]
	ago(&since)
	s.files.heard[s.to.id] = since
	if i := s.files.items[s.u.Item]; i != nil {
		ago(&i.late.since)
	}
}

// replace calls Replace until somebody knows how it has ended. If a late rename is in the way, it happens in
// the last moment.
func (s *scene) replace(t testing.TB, f *faults) (queue.Kept, error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for call := 1; ; call++ {
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		if isAnswer(err) {
			return kept, err
		}
		if kept != (queue.Kept{}) {
			t.Errorf("%+v with the error %v, after which nobody knows", kept, err)
		}
		if f != nil && (errors.Is(err, queue.ErrAtWork) || call == 3) {
			f.release() // an SMB server keeps the file closed for others until then
		}
		if errors.Is(err, queue.ErrAtWork) {
			s.wait()
		}
		if time.Now().After(deadline) {
			t.Fatalf("it never ends: %v; %q", err, s.inFolder(t))
		}
	}
}

// isAnswer reports whether an error is one of those after which Kept counts.
func isAnswer(err error) bool {
	code := wire.CodeOf(err)
	return err == nil || err == queue.ErrExists || err == queue.ErrNotMoved || errors.Is(err, queue.ErrDamaged) ||
		errors.Is(err, queue.ErrCannotMove) || errors.As(err, new(*queue.Refused)) ||
		code == wire.CodeChanged || code == wire.CodePathNotFound
}

// inFolder returns the files in the folder of the scene.
func (s *scene) inFolder(t testing.TB) map[string]string {
	t.Helper()
	all := tree(t, s.onDisk(""))
	maps.DeleteFunc(all, func(name, _ string) bool { return strings.HasSuffix(name, "/") })
	for name, stored := range all {
		if s.seals == 0 {
			break
		}
		plain, ok := s.seals.opened(stored)
		if !ok {
			t.Errorf("%q does not open: %q", name, stored)
		}
		all[name] = plain
	}
	return all
}

// contents counts the files by what is in them.
func (s *scene) contents(t testing.TB) map[string]int {
	t.Helper()
	all := map[string]int{}
	for _, content := range s.inFolder(t) {
		all[content]++
	}
	return all
}

// wantReplaced fails unless the new file has the name, the old one is in the trash, and nothing else is there.
func (s *scene) wantReplaced(t testing.TB, kept queue.Kept, err error) {
	t.Helper()
	if err != nil || kept.Old == nil || kept.Old.Path != s.old.Place || *kept.Old.Size != int64(len(s.stored(theOld))) || kept.Warning != "" {
		t.Errorf("%+v, %v", kept, err)
	}
	s.wantFiles(t, map[string]string{"a.txt": theNew, s.place(): theOld})
}

func (s *scene) wantFiles(t testing.TB, want map[string]string) {
	t.Helper()
	if got := s.inFolder(t); !maps.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// everyServer is everyDisk with the real servers that are installed.
func everyServer(t *testing.T, test func(t *testing.T, to *target)) {
	everyDisk(t, test)
	for name, make := range map[string]func(t testing.TB) *target{
		"real vsftpd":  func(t testing.TB) *target { return realFTP(t, "vsftpd", "") },
		"real proftpd": func(t testing.TB) *target { return realFTP(t, "proftpd", "") },
		"real apache":  func(t testing.TB) *target { return realApache(t).target },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, make(t))
		})
	}
}

func TestReplace(t *testing.T) {
	everyServer(t, func(t *testing.T, to *target) {
		s := newScene(t, to)
		s.wantFiles(t, map[string]string{"a.txt": theOld, s.temp(): theNew})
		kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
		s.wantReplaced(t, kept, err)
		if kept.Old != nil && (kept.Old.Kind != wire.File || !withBackend(t, to.id, func(b *rcl.Backend) bool { return isSame(b.Fs, *kept.Old, *s.old.Seen) })) {
			t.Errorf("%+v is not %+v", kept.Old, s.old.Seen)
		}
		// It can be called again, also after a restart, and with Ask.
		for range 2 {
			kept, err := s.replace(t, nil)
			s.wantReplaced(t, kept, err)
			s.restart()
			s.old.Ask = true
		}
		if n := len(s.files.items); n != 0 {
			t.Errorf("%d uploads are remembered", n)
		}
	})
}

// The table that decides everything. An answer that is wrong here loses a file.
func TestNext(t *testing.T) {
	temps := map[string]tempState{"gone": tempGone, "good": tempGood, "bad": tempBad, "unread": tempUnread}
	names := map[string]nameState{"free": nameFree, "old": nameOld, "new": nameNew, "other": nameOther}
	where := map[string]placeState{"empty": placeEmpty, "old": placeOld, "other": placeOther, "unseen": placeUnseen, "gone": placeGone}
	actions := map[string]action{
		"put away": putAway, "put new": putNew, "take back": takeBack, "read": read, "finish": finish, "exists": sayExists,
		"edited": sayEdited, "changed": sayChanged, "damaged": sayDamaged, "no folder": sayNoFolder, "not moved": sayNotMoved,
		"unknown": sayUnknown, "refused": sayRefused,
	}
	// The temporary file, the name, and the place. Then what comes next, what if somebody only asks, and what if the
	// server has just refused to give the new file the name.
	const table = `
good   free  empty  | put new   | not moved | refused
good   free  old    | put new   | put new   | take back
good   free  other  | take back | take back | take back
good   free  unseen | put new   | put new   | unknown
good   free  gone   | put new   | not moved | refused
good   old   empty  | put away  | not moved | put away
good   old   old    | exists    | exists    | exists
good   old   other  | exists    | exists    | exists
good   old   unseen | unknown   | unknown   | unknown
good   old   gone   | no folder | not moved | no folder
good   new   empty  | put away  | not moved | put away
good   new   old    | finish    | finish    | finish
good   new   other  | finish    | finish    | finish
good   new   unseen | finish    | finish    | finish
good   new   gone   | no folder | not moved | no folder
good   other empty  | changed   | not moved | changed
good   other old    | exists    | exists    | exists
good   other other  | exists    | exists    | exists
good   other unseen | unknown   | unknown   | unknown
good   other gone   | changed   | not moved | changed
gone   free  empty  | unknown   | unknown   | unknown
gone   free  old    | take back | take back | take back
gone   free  other  | take back | take back | take back
gone   free  unseen | unknown   | unknown   | unknown
gone   free  gone   | unknown   | unknown   | unknown
gone   old   empty  | damaged   | damaged   | damaged
gone   old   old    | edited    | edited    | edited
gone   old   other  | edited    | edited    | edited
gone   old   unseen | unknown   | unknown   | unknown
gone   old   gone   | unknown   | unknown   | unknown
gone   new   empty  | finish    | finish    | finish
gone   new   old    | finish    | finish    | finish
gone   new   other  | finish    | finish    | finish
gone   new   unseen | finish    | finish    | finish
gone   new   gone   | unknown   | unknown   | unknown
gone   other empty  | damaged   | damaged   | damaged
gone   other old    | edited    | edited    | edited
gone   other other  | edited    | edited    | edited
gone   other unseen | unknown   | unknown   | unknown
gone   other gone   | unknown   | unknown   | unknown
bad    free  empty  | damaged   | damaged   | damaged
bad    free  old    | take back | take back | take back
bad    free  other  | take back | take back | take back
bad    free  unseen | unknown   | unknown   | unknown
bad    free  gone   | damaged   | damaged   | damaged
bad    old   empty  | damaged   | damaged   | damaged
bad    old   old    | exists    | exists    | exists
bad    old   other  | exists    | exists    | exists
bad    old   unseen | unknown   | unknown   | unknown
bad    old   gone   | damaged   | damaged   | damaged
bad    new   empty  | damaged   | damaged   | damaged
bad    new   old    | finish    | finish    | finish
bad    new   other  | finish    | finish    | finish
bad    new   unseen | finish    | finish    | finish
bad    new   gone   | damaged   | damaged   | damaged
bad    other empty  | damaged   | damaged   | damaged
bad    other old    | exists    | exists    | exists
bad    other other  | exists    | exists    | exists
bad    other unseen | unknown   | unknown   | unknown
bad    other gone   | damaged   | damaged   | damaged
unread free  empty  | read      | not moved | refused
unread free  old    | take back | take back | take back
unread free  other  | take back | take back | take back
unread free  unseen | read      | read      | read
unread free  gone   | read      | not moved | refused
unread old   empty  | read      | not moved | read
unread old   old    | exists    | exists    | exists
unread old   other  | exists    | exists    | exists
unread old   unseen | unknown   | unknown   | unknown
unread old   gone   | no folder | not moved | no folder
unread new   empty  | read      | not moved | read
unread new   old    | finish    | finish    | finish
unread new   other  | finish    | finish    | finish
unread new   unseen | finish    | finish    | finish
unread new   gone   | no folder | not moved | no folder
unread other empty  | changed   | not moved | changed
unread other old    | exists    | exists    | exists
unread other other  | exists    | exists    | exists
unread other unseen | unknown   | unknown   | unknown
unread other gone   | changed   | not moved | changed`
	rows := 0
	for line := range strings.Lines(strings.TrimSpace(table)) {
		row := strings.Split(line, "|")
		at := strings.Fields(row[0])
		p := places{temps[at[0]], names[at[1]], where[at[2]]}
		want := func(i int) action { return actions[strings.TrimSpace(row[i])] }
		for i, got := range []action{next(p, false, 0), next(p, true, 0), next(p, false, putNew)} {
			if got != want(i+1) || got == 0 {
				t.Errorf("%s, column %d: got %d, want %d", row[0], i+1, got, want(i+1))
			}
		}
		// If the server has refused to move the old file, only that is not sent again.
		got, usual := next(p, false, putAway), want(1)
		if usual == putAway || usual == read && p.name != nameFree && p.place != placeUnseen {
			usual = sayRefused
		}
		if got != usual {
			t.Errorf("%s, without the first rename: got %d, want %d", row[0], got, usual)
		}
		rows++
	}
	if rows != len(temps)*len(names)*len(where) {
		t.Errorf("the table has %d rows", rows)
	}
}

// Every state that a call can find, made by hand. Whatever it does, the answer has to be what is there
// afterwards, and nothing but the upload may be gone.
func TestReplaceFromEveryState(t *testing.T) {
	const ( // answers
		done, exists, edited, changed, isDamaged, unknown = "done", "exists", "edited", "changed", "damaged", "unknown"
	)
	// Without something at the place in the trash, and with it.
	want := map[string][2]string{
		"good free": {done, done}, "good old": {done, exists}, "good new": {changed, done}, "good other": {changed, exists}, "good folder": {changed, exists},
		"gone free": {unknown, isDamaged}, "gone old": {isDamaged, edited}, "gone new": {done, done}, "gone other": {isDamaged, edited}, "gone folder": {isDamaged, edited},
		"bad free": {isDamaged, isDamaged}, "bad old": {isDamaged, exists}, "bad new": {isDamaged, done}, "bad other": {isDamaged, exists}, "bad folder": {isDamaged, exists},
	}
	everyServer(t, func(t *testing.T, to *target) {
		for state, answers := range want {
			for i, place := range []string{"empty", "old", "other"} {
				what := state + " " + place
				s := newScene(t, to)
				temp, name, _ := strings.Cut(state, " ")
				remove := func(path string) {
					t.Helper()
					if err := os.Remove(s.onDisk(path)); err != nil {
						t.Fatal(err)
					}
				}
				remove("a.txt")
				switch temp {
				case "gone":
					remove(s.temp())
				case "bad":
					s.write(s.temp(), damaged)
				}
				switch name {
				case "old":
					s.putOld(t, "a.txt")
				case "new":
					s.write("a.txt", theNew)
				case "other":
					s.write("a.txt", theirText)
				case "folder":
					s.write("a.txt/x", theirText)
				}
				switch place {
				case "old":
					s.putOld(t, s.place())
				case "other": // somebody has written to it in the last moment
					s.write(s.place(), "a changed old file")
				}
				before := s.contents(t)
				s.restart()
				s.wait()
				kept, err := s.files.Replace(t.Context(), s.u, s.r, s.old)
				after, files := s.contents(t), s.inFolder(t)

				answer := answers[min(i, 1)]
				switch {
				case place == "other" && state == "good free":
					answer = changed
				case place == "empty" && state == "good free" && withBackend(t, to.id, func(b *rcl.Backend) bool {
					_, isLocal := b.Fs.(*local.Fs)
					return hasRights(b) && !(isLocal && system.GOOS == "windows") // where the access list came with the upload
				}):
					answer = isDamaged // see openForAll
				case place == "empty" && state == "bad free" && withBackend(t, to.id, hidesLinks):
					answer = unknown // the old file can be there as a link
				}
				got := ""
				switch {
				case err == nil:
					got = done
				case err == queue.ErrExists:
					got = exists
				case errors.Is(err, queue.ErrDamaged):
					got = isDamaged
				case wire.CodeOf(err) == wire.CodeChanged && kept.Old != nil:
					got = edited
				case wire.CodeOf(err) == wire.CodeChanged:
					got = changed
				case !isAnswer(err):
					got = unknown
				}
				if got != answer {
					t.Errorf("%s: got %s, %v, want %s", what, got, err, answer)
				}
				if _, isThere := files[s.place()]; isThere != (kept.Old != nil) && got != unknown {
					t.Errorf("%s: it says %+v, and there is %q", what, kept, files)
				}
				if _, isThere := files[s.temp()]; got == done && (files["a.txt"] != theNew || isThere) {
					t.Errorf("%s: it says that all is done, and there is %q", what, files)
				}
				if got == isDamaged && place != "empty" && files["a.txt"] == "" {
					t.Errorf("%s: the old file has not got its name back: %q", what, files)
				}
				for content, n := range before {
					switch {
					case content == theNew && after[content] > 0, content == damaged && got == done:
						continue // the upload itself
					case after[content] != n:
						t.Errorf("%s: %q was there %d times, and is there %d times", what, content, n, after[content])
					}
				}
			}
		}
	})
}

// hasRights reports whether a target has the permissions of Unix.
func hasRights(b *rcl.Backend) bool {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
		return true
	}
	return false
}
