package volume

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/spool"
	"github.com/dogukanveziroglu/filebridge/internal/testspool"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about calls during which the kernel locks a file or a folder. Everybody who wants something there waits behind them, and
// no signal reaches him.

// takes returns how long something needs.
func takes(do func()) time.Duration {
	begun := time.Now()
	do()
	return time.Since(begun)
}

// A list from before can say that a file is not there. Then the kernel makes a new one, with the folder locked. To fetch what is there by
// now could take minutes.
func TestWriteCreateOfWhatIsThere(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/other", "x")
		p, docs := program(1), b.folder("docs")
		b.fails("this", func() error { _, err := b.Writable.Look(t.Context(), docs, "big"); return err }(), wire.CodePathNotFound)
		b.put("docs/big", strings.Repeat("b", 3<<20))
		b.set(func() { b.speed = 10 << 10 })
		for _, how := range []Access{toAppend, toChange, toSave} {
			if took := takes(func() { _, err := b.Create(t.Context(), docs, "big", how, p); b.fails("this", err, wire.CodeChanged) }); took > time.Second {
				t.Errorf("whoever makes it with %+v waits for %v", how, took)
			}
		}
		if n := b.count("open docs/big"); n != 0 {
			t.Errorf("it was read %d times", n)
		}
		_, err := b.Create(t.Context(), docs, "big", Access{Write: true, IsNew: true}, p)
		b.fails("this", err, wire.CodeExists)
		b.set(func() { b.speed = 0 })
		f := b.mustOpen(p, "docs/big", toAppend)
		b.writes(f, "end", 0)
		b.closes(f)
		if got := b.readsAs(p, "docs/big"); got != strings.Repeat("b", 3<<20)+"end" {
			t.Errorf("it has %d bytes", len(got))
		}
	})
}

// Whoever cuts a file by its path gets only what stays, and does not wait for longer than for one answer.
func TestWriteCutByPath(t *testing.T) {
	const whole = 40 << 20
	cut := func(b *writeBench, p Program, size int64) (err error, took time.Duration) {
		took = takes(func() {
			var f File
			if f, err = b.OpenFor(b.Context(), b.mustFind("big"), Access{Write: true, Size: &size}, p); err == nil {
				b.closes(f)
			}
		})
		return err, took
	}
	setUp := func(b *writeBench) string {
		text := strings.Repeat("0123456789abcdef", whole/16)
		b.put("big", text)
		b.mustFind("big")
		b.set(func() { b.speed = 1 << 20 }) // all of it takes 40 seconds
		return text
	}
	t.Run("short", func(t *testing.T) {
		writeTest(t, func(t *testing.T, b *writeBench) {
			p, text := program(1), setUp(b)
			b.spool.Set(func(s *testspool.Spool) { s.Most = 1000 }) // which is enough for what stays
			for _, size := range []int64{100, 0} {
				if err, took := cut(b, p, size); err != nil || took > 2*time.Second {
					t.Errorf("to cut it to %d bytes takes %v: %v", size, took, err)
				}
				if got := b.readsAs(p, "big"); got != text[:size] {
					t.Errorf("it has %q", got)
				}
			}
			time.Sleep(time.Minute)
			b.is("sent", b.send(), []string{"big"})
			if got := string(b.coreServer.files["big"].data); got != "" || b.trash["big"] != text {
				t.Errorf("the server has %q, and %d bytes in the trash", got, len(b.trash["big"]))
			}
		})
	})
	t.Run("long", func(t *testing.T) {
		writeTest(t, func(t *testing.T, b *writeBench) {
			p, text := program(1), setUp(b)
			if err, took := cut(b, p, whole-1); !isCode(err, wire.CodeRemoteTimeout) || took != answerLimit {
				t.Errorf("after %v: %v", took, err)
			}
			time.Sleep(2 * time.Minute)
			if rows := b.rows(); len(rows) != 0 || string(b.coreServer.files["big"].data) != text {
				t.Errorf("afterwards there are %v", rows)
			}
			b.set(func() { b.speed = 0 })
			if err, _ := cut(b, p, whole+3); err != nil {
				t.Error(err)
			}
			if got := b.readsAs(p, "big"); got != text+"\x00\x00\x00" {
				t.Errorf("a longer one has %d bytes", len(got))
			}
		})
	})
	// Whoever opens the same file meanwhile never takes a part of it for all: the file is cut for him too, or he gets all of it.
	for name, isKilled := range map[string]bool{"with another program": false, "killed beside another program": true} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				want, size, file := setUp(b), int64(20<<20), b.mustFind("big")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var all sync.WaitGroup
				all.Go(func() {
					f, err := b.OpenFor(ctx, file, Access{Write: true, Size: &size}, program(1))
					if (err != nil) != isKilled {
						t.Errorf("to cut it: %v", err)
					}
					if err == nil {
						b.closes(f)
					}
				})
				time.Sleep(time.Second)
				var got string
				all.Go(func() {
					f := b.mustOpen(program(2), "big", toChange)
					defer f.Close()
					got, _ = b.all(f)
				})
				time.Sleep(time.Second)
				if isKilled {
					cancel()
				} else {
					want = want[:size]
				}
				if all.Wait(); got != want {
					t.Errorf("the other one has %d bytes and not %d", len(got), len(want))
				}
			})
		})
	}
}

// A program that deletes, renames or makes something holds up the folder. All that it waits for has the time of one answer.
func TestWriteWaitsTogether(t *testing.T) {
	for name, do := range map[string]func(b *writeBench, docs Node, p Program) error{
		"create": func(b *writeBench, docs Node, p Program) error {
			_, err := b.Create(b.Context(), docs, "new", toSave, p)
			return err
		},
		"mkdir": func(b *writeBench, docs Node, _ Program) error {
			_, err := b.Writable.MakeFolder(b.Context(), docs, "new", 0o755, Program{})
			return err
		},
		"rename": func(b *writeBench, docs Node, p Program) error {
			return b.Rename(b.Context(), docs, "a", docs, "b", false, p)
		},
		"rmdir": func(b *writeBench, docs Node, p Program) error { return b.RemoveFolder(b.Context(), docs, "empty", p) },
		"chmod": func(b *writeBench, docs Node, p Program) error {
			return b.Writable.SetMode(b.Context(), Node{Path: "docs/deep/a", Kind: wire.File}, 0o600, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("docs/a", "x")
				b.put("docs/empty/", "")
				b.put("docs/deep/a", "x")
				docs := b.folder("docs")
				time.Sleep(time.Minute) // so everything is asked again
				b.set(func() { b.delay = 16 * time.Second })
				var err error
				if took := takes(func() { err = do(b, docs, program(1)) }); took > answerLimit || !isCode(err, wire.CodeRemoteTimeout) {
					t.Errorf("after %v: %v", took, err)
				}
				time.Sleep(time.Minute)
			})
		})
	}
}

// A file whose copy is just getting its name at the server cannot be renamed. That is no failure of the server, and nothing has happened.
func TestWriteWaitsForTheCopy(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.stops = func(ctx context.Context) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}
		ctx, cancel := hurry(t.Context())
		defer cancel()
		took := takes(func() { b.fails("this", b.common.writes.with.Steps.Stop(ctx, 1), wire.CodeInUse) })
		if took != answerLimit {
			t.Errorf("after %v", took)
		}
	})
}

// If a deletion has no answer, the next ones do not wait for one: each of them holds up the folder. Lists and files of the same folder are
// read as before, and after a while somebody tries again.
func TestWriteManyDeletions(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/other", "read me")
		b.put("fine/a", "x")
		b.put("docs/deep/a", "x")
		for i := range 5 {
			b.put(fmt.Sprint("docs/", i), "x")
		}
		p := program(1)
		docs := b.folder("docs")
		if _, err := b.List(t.Context(), docs); err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			b.freeze(fmt.Sprint("docs/", i))
		}
		took := takes(func() {
			for i := range 5 {
				b.fails("this", b.Remove(t.Context(), docs, fmt.Sprint(i), p), wire.CodeRemoteTimeout)
			}
			_, err := b.Writable.MakeFolder(t.Context(), docs, "new", 0o755, Program{})
			b.fails("this", err, wire.CodeRemoteTimeout)
			b.fails("this", b.Rename(t.Context(), docs, "other", b.folder("fine"), "other", false, p), wire.CodeRemoteTimeout)
		})
		if took > answerLimit+time.Second {
			t.Errorf("all of them together took %v", took)
		}
		time.Sleep(6 * time.Second) // so the list is an old one
		took = takes(func() {
			if got := b.readsAs(p, "docs/other"); got != "read me" {
				t.Errorf("the other file has %q", got)
			}
			b.saves(p, "docs/saved", "x")
			b.removes(p, "fine/a", "")
			b.removes(p, "docs/deep/a", "")
		})
		if took > time.Second {
			t.Errorf("others had to wait for %v", took)
		}
		for i := range 5 {
			b.thaw(fmt.Sprint("docs/", i))
		}
		time.Sleep(silentFor)
		for i := range 5 {
			b.removes(p, fmt.Sprint("docs/", i), "")
		}
	})
}

// While the disk is busy with all of a large file, others can write to that file, and close what they have open. Only whoever wants to know
// that it is on the disk waits, and that does not hold up the sleep of the computer.
func TestWriteWhileTheDiskIsBusy(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.saves(program(1), "large", "0123456789")
		first, second, idle := b.mustOpen(program(1), "large", toAppend), b.mustOpen(program(2), "large", toAppend), b.mustOpen(program(3), "large", toChange)
		b.writes(first, "a", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Slow = func(int64) { time.Sleep(20 * time.Second) } })
		saved := make(chan error, 1)
		go func() { saved <- first.Flush() }()
		time.Sleep(time.Second)
		took := takes(func() {
			b.writes(second, "b", 0)
			b.closes(idle)
			b.fails("this", func() error { _, err := b.Writable.Look(t.Context(), b.Writable.Root(), "none"); return err }(), wire.CodePathNotFound)
		})
		if took > time.Second {
			t.Errorf("others had to wait for %v", took)
		}
		if err := <-saved; err != nil {
			t.Error(err)
		}
		go func() { saved <- second.Flush() }()
		time.Sleep(time.Second)
		if took := takes(func() { b.common.Sleep(true) }); took > diskPatience {
			t.Errorf("the computer goes to sleep after %v", took)
		}
		if err := <-saved; !errors.Is(err, errAsleep) {
			t.Errorf("the program that waits gets %v", err)
		}
		b.common.Sleep(false)
		b.spool.Set(func(s *testspool.Spool) { s.Slow = nil })
		first.Close()
		second.Close()
		time.Sleep(time.Minute)
		b.is("sent", b.send(), []string{"large"})
		if got := string(b.coreServer.files["large"].data); got != "0123456789ab" {
			t.Errorf("the server has %q", got)
		}
	})
}

// If the rest of a large file does not come because the disk is full, the version is not whole for ever. Nothing that was deleted goes for it.
func TestWriteWithoutTheRest(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "gone", "put me back")
		b.saves(p, "large", "good")
		time.Sleep(3 * time.Second)
		b.removes(p, "gone", "")
		f := b.mustOpen(p, "large", toAppend)
		b.writes(f, "+", 0)
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == "write" || call == "sync" {
					return fmt.Errorf("%w: %w", spool.ErrMissing, spool.ErrFull)
				}
				return nil
			}
		})
		if _, _, err := f.Write(t.Context(), []byte("+"), AtEnd); !errors.Is(err, ErrFull) {
			t.Errorf("the next write: %v", err)
		}
		if err := f.Flush(); !errors.Is(err, ErrFull) {
			t.Errorf("the close: %v", err)
		}
		f.Close()
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		time.Sleep(time.Second)
		b.is("changes", b.rows(), []string{"deleted gone", "settling large", "incomplete large"})
	})
}

// If a server does not say whether a folder is a link, nobody asks it again for a while: the kernel locks the folder for each deletion. The
// computer can go to sleep while a program waits for that answer.
func TestWriteAsksASilentServerForLinks(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		for i := range 6 {
			b.put(fmt.Sprint("docs/", i), "x")
		}
		p, docs := program(1), b.folder("docs")
		lists := func() {
			t.Helper()
			if _, err := b.List(t.Context(), docs); err != nil {
				t.Fatal(err)
			}
		}
		lists()
		b.freeze("docs")
		took := takes(func() {
			for i := range 5 {
				b.fails("this", b.Remove(t.Context(), docs, fmt.Sprint(i), p), wire.CodeRemoteTimeout)
			}
		})
		if took > answerLimit {
			t.Errorf("all of them together took %v", took)
		}
		b.thaw("docs")
		time.Sleep(time.Minute)
		b.removes(p, "docs/0", "")
		time.Sleep(time.Minute)
		lists()
		b.freeze("docs")
		ended := make(chan error, 1)
		go func() { ended <- b.Remove(t.Context(), docs, "1", p) }()
		time.Sleep(time.Second)
		if took := takes(func() { b.common.Sleep(true) }); took > 0 {
			t.Errorf("the computer goes to sleep after %v", took)
		}
		b.fails("this", <-ended, wire.CodeRemoteUnreachable)
		b.common.Sleep(false)
		b.thaw("docs")
		b.removes(p, "docs/1", "")
	})
}

// The computer can only go to sleep when no program waits any more, also not for a step of the queue.
func TestWriteAndSleep(t *testing.T) {
	for name, do := range map[string]func(b *writeBench, docs Node, p Program) error{
		"remove": func(b *writeBench, docs Node, p Program) error { return b.Remove(b.Context(), docs, "a", p) },
		"rename": func(b *writeBench, docs Node, p Program) error {
			return b.Rename(b.Context(), docs, "a", docs, "b", false, p)
		},
		"mkdir": func(b *writeBench, docs Node, _ Program) error {
			_, err := b.Writable.MakeFolder(b.Context(), docs, "new", 0o755, Program{})
			return err
		},
		"chmod": func(b *writeBench, docs Node, p Program) error {
			n, err := b.Look(b.Context(), docs, "a")
			if err != nil {
				return err
			}
			return b.Writable.SetMode(b.Context(), n, 0o600, p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("docs/a", "x")
				docs := b.folder("docs")
				if _, err := b.List(t.Context(), docs); err != nil {
					t.Fatal(err)
				}
				b.writeSteps.set(func() { b.before = func() { b.freeze("docs") } })
				ended := make(chan error, 1)
				go func() { ended <- do(b, docs, program(1)) }()
				time.Sleep(5 * time.Second)
				if took := takes(func() { b.common.Sleep(true) }); took > 0 {
					t.Errorf("the computer goes to sleep after %v", took)
				}
				synctest.Wait()
				select {
				case err := <-ended:
					b.fails("this", err, wire.CodeRemoteUnreachable)
				default:
					t.Error("the program still waits")
				}
				b.fails("this", do(b, docs, program(1)), wire.CodeRemoteUnreachable)
				b.common.Sleep(false)
				b.thaw("docs")
				if err := do(b, docs, program(1)); err != nil {
					t.Errorf("when the computer is awake: %v", err)
				}
			})
		})
	}
}

// An FTP server never says for certain that something is missing. Programs can make files and folders there all the same.
func TestWriteOnFTP(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.set(func() { b.isFTP = true })
		b.put("docs/there", "old")
		p, docs := program(1), b.folder("docs")
		b.saves(p, "docs/new", "text")
		if _, err := b.Writable.MakeFolder(t.Context(), docs, "folder", 0o755, Program{}); err != nil {
			t.Errorf("a new folder: %v", err)
		}
		if err := b.Rename(t.Context(), docs, "new", docs, "other", false, p); err != nil {
			t.Errorf("a rename: %v", err)
		}
		time.Sleep(time.Minute)
		b.is("sent", b.send(), []string{"docs/other"})
		// Such a server does not show a name either that is too long for it.
		_, err := b.Create(t.Context(), docs, strings.Repeat("x", LongestName+1), toSave, p)
		b.fails("this", err, wire.CodeRemoteError)
		// In an encrypted folder it is longer there, and only the layer knows that.
		// Without one, the disk of this computer says of such a name only that it is not there.
		b.saves(p, "docs/not sent", "text")
		for code, cause := range map[wire.Code]error{wire.CodeBadRequest: errors.Join(wire.Unseen("nobody can tell"), syscall.ENAMETOOLONG), wire.CodePathNotFound: syscall.ENAMETOOLONG} {
			name := "long " + string(code)
			b.set(func() { b.coreServer.fails["docs/"+name] = wire.Errorf(code, "%w", cause) })
			_, err := b.Create(t.Context(), docs, name, toSave, p)
			b.fails("a name that is too long only at the server", err, code)
			b.fails("a rename to it", b.Rename(t.Context(), docs, "not sent", docs, name, false, p), code)
		}
	})
}

// A file loses its name at the moment in which a program writes to it, and gets another one for that. Nobody may take it for deleted then: it
// would stay open for ever, and never be sent.
func TestWriteWhileItsNameGoes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.saves(p, "a", "first")
		f := b.mustOpen(p, "a", toAppend)
		b.saves(p, "b", "second")
		b.renames(p, "b", "a", "")
		w := b.common.writes
		b.spool.Set(func(s *testspool.Spool) {
			s.Fail = func(call string, _ int64) error {
				if call == "copy" { // it is about to get its new name
					w.isDeleted(thing{edit: f.(*handle).edit, node: Node{Kind: wire.File}}, nil)
				}
				return nil
			}
		})
		b.writes(f, "+", 0)
		b.spool.Set(func(s *testspool.Spool) { s.Fail = nil })
		b.closes(f)
		time.Sleep(time.Minute)
		if sent := b.send(); len(sent) != 2 || !strings.HasPrefix(sent[1], "a (conflict") {
			t.Errorf("sent: %v, and there are still %v", sent, b.rows())
		}
	})
}

// A server is frozen, and nobody can say what is a link. A program deletes files that only this computer has: that comes to its end while the
// kernel still waits, and it can be undone.
func TestWriteDeletionsHereWithoutAnAnswer(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/a.txt", "a")
		p := program(1)
		for _, name := range []string{"0", "1", "2", "3", "4", "5"} {
			b.saves(p, "docs/"+name, name)
		}
		docs := b.folder("docs")
		time.Sleep(time.Hour) // no list counts any more
		b.freeze("")
		_, err := b.List(t.Context(), docs)
		b.fails("the list", err, wire.CodeRemoteTimeout) // and for a while, nobody waits for this folder again
		if took := takes(func() { err = b.Remove(t.Context(), docs, "0", program(2)) }); err != nil || took > time.Millisecond {
			t.Errorf("right after that, in %v: %v", took, err)
		}
		time.Sleep(time.Minute)
		begun := time.Now()
		for _, name := range []string{"1", "2", "3"} {
			if err := b.Remove(t.Context(), docs, name, program(2)); err != nil {
				t.Errorf("%s after %v: %v", name, time.Since(begun), err)
			}
		}
		if err := b.Rename(t.Context(), docs, "4", b.Writable.Root(), "4", false, program(2)); err == nil {
			t.Error("a rename to a place that nobody has looked at")
		}
		if passed := time.Since(begun); passed > 2*time.Minute {
			t.Errorf("after %v", passed)
		}
		b.thaw("")
		b.is("changes", b.rows(), []string{"deleted docs/0", "deleted docs/1", "deleted docs/2", "deleted docs/3", "settling docs/4", "settling docs/5"})
	})
}
