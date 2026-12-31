package volume

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about two programs that do something with one file at the same moment, and about answers that are older than what a program
// here has done since.

// putsLog puts a file there that needs 400 ms to get here, and appends opens it and adds a line.
func (b *writeBench) putsLog() string {
	text := strings.Repeat("a line\n", 40_000)
	b.put("log", text)
	time.Sleep(time.Minute) // or the last list, which does not have it, would still count
	b.set(func() { b.delay, b.speed = 100*time.Millisecond, 1<<20 })
	return text
}

func (b *writeBench) appends(by Program, path, line string) {
	b.coreBench.Helper()
	f, err := b.opens(by, path, toAppend)
	if err == nil {
		_, _, err = f.Write(b.Context(), []byte(line), AtEnd)
	}
	if err != nil {
		b.Errorf("%q: %v", line, err)
		return
	}
	b.closes(f)
}

// Two programs add a line to a file that has to be fetched first. The second one has asked the server before the first one has begun, and
// gets its answer when the file is on its way. Both lines are there.
func TestWriteAppendTogether(t *testing.T) {
	for _, after := range []int{0, 110, 250, 300} {
		t.Run(fmt.Sprint("after ", after, " ms"), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				was := b.putsLog()
				done := make(chan bool)
				for i, line := range []string{"first\n", "second\n"} {
					go func() {
						time.Sleep(time.Duration(i*after) * time.Millisecond)
						b.appends(program(i+1), "log", line)
						done <- true
					}()
				}
				<-done
				<-done
				time.Sleep(changes.Longest)
				b.is("sent", b.send(), []string{"log"})
				if got := strings.TrimPrefix(b.at("log"), was); got != "first\nsecond\n" && got != "second\nfirst\n" {
					t.Errorf("the new lines are %q", got)
				}
			})
		})
	}
}

// standStill waits until every other goroutine of a test waits for something. A lock does not count as that for synctest.Wait, so that would
// never return.
func standStill() {
	stacks := make([]byte, 16<<20)
	for {
		all := strings.Split(string(stacks[:runtime.Stack(stacks, true)]), "\n\n")
		_, own, _ := strings.Cut(strings.SplitN(all[0], "\n", 2)[0], "synctest bubble ")
		ids := map[string]bool{} // of the goroutines of this test
		for _, stack := range all {
			if state, _, _ := strings.Cut(stack, "\n"); strings.HasSuffix(state, "synctest bubble "+own) {
				ids[strings.Fields(state)[1]] = true
			}
		}
		isBusy := func(stack string) bool {
			state, rest, _ := strings.Cut(stack, "\n")
			if !strings.Contains(state, "synctest bubble ") {
				// While one of them helps to collect garbage, the system says nothing of its test.
				_, parent, _ := strings.Cut(rest, " in goroutine ")
				return ids[strings.SplitN(parent, "\n", 2)[0]]
			}
			return strings.HasSuffix(state, "synctest bubble "+own) && !strings.Contains(state, "(durable)") && !strings.Contains(state, "[sync.")
		}
		if !slices.ContainsFunc(all[1:], isBusy) {
			return
		}
		runtime.Gosched()
	}
}

// The same if the answer comes in the short moment in which the row of the first program is there, and its fetch is not.
func TestWriteAppendAtOnce(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("log", "old\n")
		asked, answer := make(chan bool), make(chan bool)
		done := make(chan bool)
		go func() {
			defer close(done)
			other := b.volume("") // or both would wait for the same answer
			n, err := other.Look(t.Context(), other.Root(), "log")
			if err != nil {
				t.Error(err)
				return
			}
			b.set(func() {
				b.underway = func(string) {
					b.set(func() { b.underway = nil })
					close(asked)
					<-answer
				}
			})
			f, err := other.OpenFor(t.Context(), n, toAppend, program(2))
			if err != nil {
				t.Error(err)
				return
			}
			b.writes(f, "second\n", 0)
			b.closes(f)
		}()
		<-asked
		b.common.writes.hears(func(...int64) {
			b.common.writes.hears(nil)
			close(answer)
			standStill()                            // the other one has seen the row, or waits until it may
			b.set(func() { b.delay = time.Second }) // and it has done something with that before the first one has its file
		})
		b.appends(program(1), "log", "first\n")
		<-done
		time.Sleep(changes.Longest)
		b.send()
		if got := b.at("log"); !strings.Contains(got, "first\n") || !strings.Contains(got, "second\n") {
			t.Errorf("the server has %q, and the changes are %q", got, b.rows())
		}
	})
}

// The news of a rename make memory forget what we have sent into a folder. They can come between the look of a program and its open. The file is
// still ours then, and stays one file for all who have it open.
func TestWriteOpenWhenMemoryHasForgotten(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		b.saves(program(1), "docs/a.txt", "one")
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/a.txt"})
		w := b.common.writes
		forgets := func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.forgetsBelow(wire.Location{Connection: "c_1", Path: "docs"}, true, time.Now())
		}
		opens := func(by Program) File {
			t.Helper()
			forgets() // so the version is that of the table, which does not know how often a program has written
			n := b.mustFind("docs/a.txt")
			forgets()
			f, err := b.OpenFor(t.Context(), n, toChange, by)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		first, second := opens(program(1)), opens(program(2))
		b.writes(second, "two", 0)
		if got, err := b.all(first); err != nil || got != "two" {
			t.Errorf("the other program reads %q, %v", got, err)
		}
		b.closes(first)
		b.closes(second)
	})
}

// A program is killed in the middle of a file, and the disk is slow in the moment in which the half goes aside. Whoever opens the file just
// then waits for that, and gets the good one and no error.
func TestWriteOpenWhileHalfAFileGoesAside(t *testing.T) {
	for name, how := range map[string]Access{"read": toRead, "change": toChange, "append": toAppend} {
		for _, isFirst := range []bool{false, true} { // whether it waits already when the half is found
			t.Run(fmt.Sprintf("%s, first %t", name, isFirst), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.saves(program(1), "a.txt", "good")
					killed, other := b.mustOpen(program(1), "a.txt", toSave), b.mustOpen(program(3), "b.txt", toSave)
					b.writes(killed, "ha", 0)
					b.writes(other, "b", 0)
					isHeld, goOn := make(chan bool), make(chan bool)
					var all sync.WaitGroup
					all.Go(func() {
						err := b.writeSteps.db.Write(t.Context(), func(*sql.Tx) error {
							close(isHeld)
							<-goOn
							return nil
						})
						if err != nil {
							t.Error(err)
						}
					})
					<-isHeld
					all.Go(func() { b.closes(other) }) // so both of the next ones wait for their turn to write something down
					standStill()
					opens := func() {
						all.Go(func() {
							f, err := b.opens(program(2), "a.txt", how)
							if err != nil {
								t.Errorf("it gets the error %v", err)
								return
							}
							if got, err := b.all(f); err != nil || got != "good" {
								t.Errorf("it reads %q, %v", got, err)
							}
							b.closes(f)
						})
						standStill()
					}
					if isFirst {
						opens()
					}
					all.Go(func() { killed.Abandon(nil) })
					standStill()
					if !isFirst {
						opens()
					}
					close(goOn)
					all.Wait()
					b.is("changes", b.rows(), []string{"settling a.txt", "settling b.txt", "interrupted a.txt"})
				})
			})
		}
	}
}

// The same if that program is found dead at any moment of the open: whoever waits for the file has nothing of the half yet.
func TestWriteOpenWhileAProgramDies(t *testing.T) {
	for name, how := range map[string]Access{"read": toRead, "change": toChange, "append": toAppend} {
		for n, hasCome := 1, true; hasCome; n++ {
			t.Run(fmt.Sprintf("%s, at moment %d", name, n), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					b := newWriteBench(t)
					b.saves(program(1), "a.txt", "good")
					killed := b.mustOpen(program(1), "a.txt", toSave)
					b.writes(killed, "ha", 0)
					var count atomic.Int64
					synctest.Wait() // whoever still tidies up could look for the function just now, and also after the open
					b.common.writes.moment = func() {
						if count.Add(1) == int64(n) {
							killed.Abandon(nil)
						}
					}
					f, err := b.opens(program(2), "a.txt", how)
					if hasCome = count.Swap(int64(n)) >= int64(n); !hasCome {
						killed.Abandon(nil)
						f.Close()
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if got, err := b.all(f); err != nil || got != "good" {
						t.Errorf("it reads %q, %v", got, err)
					}
					if how.Write {
						b.writes(f, "!", 4)
					}
					b.closes(f)
				})
			})
		}
	}
}

// A program was killed in the middle of a file while another one still has it open that has closed it once, for a child: that one could still go on with
// the file. Whoever empties the file or cuts it by its path has nothing of the half, so it gets the good one and no error.
func TestWriteOpenAfterAProgramHasDied(t *testing.T) {
	for name, how := range map[string]Access{"empty": toSave, "cut": {Write: true, Size: new(int64(2))}} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.saves(program(1), "log", "good")
				killed, other := b.mustOpen(program(1), "log", toAppend), b.mustOpen(program(2), "log", toAppend)
				b.writes(killed, "+ha", AtEnd)
				b.writes(other, "+line", AtEnd)
				if err := other.Flush(); err != nil {
					t.Fatal(err)
				}
				killed.Abandon(nil)
				f, err := b.opens(program(3), "log", how)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := f.Write(t.Context(), []byte("!"), AtEnd); err != nil {
					t.Fatal(err)
				}
				b.closes(f)
				other.Close()
				b.is("changes", b.rows(), []string{"settling log", "interrupted log"})
				b.is("content", b.readsAs(program(1), "log"), map[string]string{"empty": "!", "cut": "go!"}[name])
			})
		})
	}
}

// The same while a third one deletes the file, and nobody here knows yet that it has gone.
func TestWriteOpenOfAHalfThatIsJustGone(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("log", "good")
		killed, other := b.mustOpen(program(1), "log", toAppend), b.mustOpen(program(2), "log", toAppend)
		b.writes(killed, "+ha", AtEnd)
		b.writes(other, "+line", AtEnd)
		if err := other.Flush(); err != nil {
			t.Fatal(err)
		}
		killed.Abandon(nil)
		done := make(chan bool)
		b.writeSteps.set(func() {
			told := b.writeSteps.told
			b.writeSteps.told = func(is changes.News) {
				b.writeSteps.set(func() { b.writeSteps.told = told })
				go func() {
					defer close(done)
					f, err := b.opens(program(3), "log", toSave)
					if isCode(err, wire.CodePathNotFound) { // the kernel looks again, and makes a new one
						f, err = b.opens(program(3), "log", toSave)
					}
					if err != nil {
						t.Error(err)
						return
					}
					b.writes(f, "new", 0)
					b.closes(f)
				}()
				time.Sleep(time.Second)
				told(is)
			}
		})
		b.removes(program(1), "log", "")
		<-done
		other.Close()
		b.is("content", b.readsAs(program(1), "log"), "new")
	})
}

// An editor gives its new file the name of one that another program is just fetching. What that one writes gets the name of a conflict.
func TestWriteRenameOverWhatIsFetched(t *testing.T) {
	for _, after := range []int{150, 250, 350, 450} {
		t.Run(fmt.Sprint("after ", after, " ms"), func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.saves(program(2), "tmp", "new")
				b.putsLog()
				done := make(chan bool)
				go func() {
					b.appends(program(1), "log", "a line of the first\n")
					close(done)
				}()
				time.Sleep(time.Duration(after) * time.Millisecond)
				b.renames(program(2), "tmp", "log", "")
				<-done
				time.Sleep(changes.Longest)
				sent := b.send()
				b.is("the server", b.at("log"), "new")
				if len(sent) != 2 || !strings.HasPrefix(sent[1], "log (conflict ") || !strings.HasSuffix(b.at(sent[1]), "a line of the first\n") {
					t.Errorf("sent %q", sent)
				}
				b.is("the spool", len(b.spool.Files()), 0)
			})
		})
	}
}

// A shell opens a file for a program that needs long until it says something. Meanwhile another one adds lines, and they get to the server. What the
// first one writes then goes to the same file: nobody else has changed it, so there is no conflict. It is the same if it has read one of the lines, or if
// it empties the file: then what the other one has saved is in the trash.
func TestWriteAfterALineOfAnother(t *testing.T) {
	const others = "second\nthird\n"
	for name, does := range map[string]func(b *writeBench, f File){
		"it writes": func(*writeBench, File) {},
		"it has read": func(b *writeBench, f File) {
			got, err := b.all(f)
			b.is("the open file", fmt.Sprint(got, err), fmt.Sprint("second\n", nil))
		},
		"it empties it": nil,
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				f := b.mustOpen(program(1), "log", toSave)
				b.appends(program(2), "log", "second\n")
				if does != nil {
					does(b, f)
				}
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"log"})
				b.appends(program(2), "log", "third\n")
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"log"})
				if does == nil {
					if err := f.Truncate(t.Context(), 0); err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := f.Write(t.Context(), []byte("first\n"), AtEnd); err != nil {
					t.Fatal(err)
				}
				b.closes(f)
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string{"log"})
				if does != nil {
					b.is("the server", b.at("log"), others+"first\n")
					return
				}
				b.is("the server", b.at("log"), "first\n")
				b.is("the trash", b.trash["log"], others)
			})
		})
	}
}

// A front asks whether a file is here, because it can grow then. That is so for everybody who has it open as soon as somebody opens it to write,
// also through another volume, and until the server has it and nobody has it open any more.
func TestWriteSaysWhatIsHere(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/log", "first\n")
		other := b.volume("docs")
		reads := func() File { return b.mustOpen(program(1), "docs/log", toRead) }
		before := reads()
		b.is("what is at the server is here", fmt.Sprint(before.Node().IsHere), "false")
		f, err := b.opensIn(other, program(2), "log", toAppend)
		if err != nil {
			t.Fatal(err)
		}
		after := reads()
		b.is("what somebody has open to write is here", fmt.Sprint(before.Node().IsHere, after.Node().IsHere, f.Node().IsHere), "true true true")
		b.writes(f, "second\n", AtEnd)
		n := after.Node()
		for _, one := range []File{before, after, f} {
			b.closes(one)
		}
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"docs/log"})
		last, err := b.OpenFor(t.Context(), n, toRead, program(1)) // the kernel has kept it, and nobody looks again
		if err != nil {
			t.Fatal(err)
		}
		b.is("what was sent is here", fmt.Sprint(last.Node().IsHere), "false")
		b.closes(last)
	})
}

// Programs of this computer save, delete and rename at one place, one after the other. The last one wins, as on a disk, whatever the others have seen
// there before, and nobody has a conflict with nobody. But what somebody else has saved last at the server stays: none of them has seen that.
func TestWriteOneAfterTheOther(t *testing.T) {
	for script, want := range map[string]string{
		"1 saves b 01, 2 saves b 02, 1 saves b 03":                                                           "b=03",
		"1 saves b 01, 2 removes b, 3 renames c b, 1 saves b 09, 4 renames b free":                           "free=09",
		"1 saves b 01, 2 saves b 02, 1 removes b":                                                            "",
		"1 saves b 01, 2 saves b 02, 1 renames b free":                                                       "free=02",
		"1 reads a, 2 saves a 02, 1 saves a 03":                                                              "a=03",
		"1 reads a, 2 removes a, 2 saves a 02, 1 saves a 03":                                                 "a=03",
		"1 reads a, 2 removes a, 2 renames c a, 1 removes a":                                                 "",
		"1 reads a, 2 renames a a~, 2 saves a 02, 2 removes a~, 1 saves a 03":                                "a=03",
		"1 opens a, 2 saves a 02, 1 changes a 3":                                                             "a=32",
		"1 opens a, 2 saves a 02, 1 empties a, 1 changes a 03":                                               "a=03",
		"1 opens new, at once 2 saves b 02, at once 1 changes new 01, at once 3 renames new b, 2 saves b 03": "b=03", // it is older than what it replaces
		"1 saves b 01, 2 saves b 02, else saves b X, 1 saves b 03":                                           "b=X conflict=03",
		"1 saves b 01, 2 removes b, else saves b X, 1 saves b 03":                                            "b=X conflict=03",
		"1 saves b 01, 2 removes b, 3 renames c b, else saves b X, 1 saves b 03":                             "b=X conflict=03",
		"1 reads a, else saves a X, 2 reads a, 1 saves a 03":                                                 "a=X conflict=03",
		"1 reads a, 2 reads a, else saves a X, 2 saves a 02, 1 saves a 03":                                   "a=X conflict=02 conflict=03",
		"1 reads a, 2 saves a 02, else saves a X, 1 removes a":                                               "a=X busy",
		"1 opens a, 2 saves a 02, else saves a X, 1 empties a, 1 changes a 03":                               "a=X conflict=03",
		"1 opens a, 2 saves a 02, else saves a X, 1 reads a, 1 changes a 3":                                  "a=X conflict=32",
		// What somebody else has saved was only away for a moment, and program 1 still has not seen it.
		"1 reads a, else saves a X, 2 renames a a~, 2 renames a~ a, 1 saves a 03":                             "a=X conflict=03",
		"1 reads a, else saves a X, 2 renames a a~, 2 renames a~ a, 1 removes a":                              "a=X busy",
		"1 reads a, else saves a X, 2 renames a t, 2 renames c a, 2 renames a c, 2 renames t a, 1 saves a 03": "a=X conflict=03",
		"1 reads a, else saves a X, 2 renames a a~, 2 renames a~ a, 2 saves a 02, 1 saves a 03":               "a=03",
		// A new time for what somebody else has saved is no reason to believe that everybody has seen it.
		"1 reads a, else saves a X, 2 touches a, 1 saves a 03":                                                "a=X conflict=03",
		"1 reads a, else saves a X, 2 touches a, 1 removes a":                                                 "a=X busy",
		"1 reads a, else saves a X, 2 touches a, 3 opens a, 3 closes a, 1 saves a 03":                         "a=X conflict=03",
		"1 opens a, else saves a X, 2 touches a, 1 empties a, 1 changes a 03":                                 "a=X conflict=03",
		"1 reads a, else saves a X, 2 touches a, 2 renames a a~, 2 renames a~ a, 1 saves a 03":                "a=X conflict=03",
		"1 reads a, else saves a X, 2 touches a, 2 renames a a~, 2 renames c a, 2 renames a~ a, 1 saves a 03": "a=X conflict=03",
		"1 reads a, 2 touches a, 3 renames c a, 1 saves a 03":                                                 "a=03",
		"1 reads a, 2 touches c, 2 renames c a, 1 saves a 03":                                                 "a=03",
		"1 reads a, else saves a X, 2 touches c, 2 renames c a, 1 saves a 03":                                 "a=03",
		// Here it has seen what it replaces.
		"1 opens a, 2 saves a 02, else saves a X, 1 reads a, 1 empties a, 1 changes a 03": "a=03",
	} {
		t.Run(script, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("a", "of the server")
				b.put("c", "of the server, too")
				var open File
				started, all := b.started, []string{}
				for step := range strings.SplitSeq(script, ", ") {
					step, isAtOnce := strings.CutPrefix(step, "at once ")
					if !isAtOnce {
						time.Sleep(changes.Longest)
						b.send()
					}
					var who, does, path, more string
					fmt.Sscan(step, &who, &does, &path, &more)
					number, _ := strconv.Atoi(who)
					by, err := Program{PID: number, Start: started}, error(nil)
					switch does {
					case "saves":
						if who == "else" {
							b.put(path, more)
						} else {
							b.saves(by, path, more)
						}
					case "reads":
						b.readsAs(by, path)
					case "removes":
						err = b.Remove(t.Context(), b.folder(""), path, by)
					case "renames":
						err = b.Writable.Rename(t.Context(), b.folder(""), path, b.folder(""), more, false, by)
					case "opens":
						open = b.mustOpen(by, path, toChange)
						_, err = b.all(open)
					case "touches":
						err = b.Writable.SetTime(t.Context(), b.mustFind(path), timeOf, by)
					case "closes":
						b.closes(open)
					case "empties":
						err = open.Truncate(t.Context(), 0)
					case "changes":
						b.writes(open, more, 0)
						b.closes(open)
					}
					if isCode(err, wire.CodeChanged) {
						all = append(all, "busy")
					} else if err != nil {
						t.Errorf("%s: %v", step, err)
					}
				}
				time.Sleep(changes.Longest)
				b.send()
				b.set(func() {
					for path, f := range b.coreServer.files {
						if strings.Contains(path, " (conflict ") {
							path = "conflict"
						}
						if f.kind == wire.File && !strings.HasPrefix(string(f.data), "of the server") && !strings.HasPrefix(path, ".filebridge-trash/") {
							all = append(all, path+"="+string(f.data))
						}
					}
				})
				slices.Sort(all)
				b.is("the server", strings.Join(all, " "), want)
			})
		})
	}
}

// A program makes a folder, and until the server has it, another one wants the same name for a folder or for a file. Only one of them gets it, and the
// other one hears that. Neither of them has a conflict with anybody.
func TestWriteWhileAFolderIsMade(t *testing.T) {
	for name, does := range map[string]func(b *writeBench, w Writable) error{
		"a folder": func(b *writeBench, w Writable) error {
			_, err := w.MakeFolder(b.Context(), w.Root(), "n", 0o755, program(2))
			return err
		},
		"a file": func(b *writeBench, w Writable) error {
			f, err := w.Create(b.Context(), w.Root(), "n", toSave, program(2))
			if err == nil {
				b.closes(f)
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				other := b.volume("")
				heard := make(chan error, 1)
				b.writeSteps.set(func() {
					b.before = func() {
						go func() { heard <- does(b, other) }()
						time.Sleep(time.Second)
					}
				})
				if _, err := b.Writable.MakeFolder(t.Context(), b.Writable.Root(), "n", 0o755, program(1)); err != nil {
					t.Errorf("the first one hears %v", err)
				}
				err := <-heard
				if isCode(err, wire.CodeChanged) { // the kernel looks again
					err = does(b, other)
				}
				if !isCode(err, wire.CodeExists) {
					t.Errorf("the second one hears %v", err)
				}
				time.Sleep(changes.Settle)
				b.is("sent", b.send(), []string(nil))
			})
		})
	}
}

// A program takes the only other file out of a folder, or deletes it, and before anybody here knows that the server has done it, another one saves a new
// file there. That waits for no file that has gone: it would look as if the folder were another one.
func TestWriteBesideAFileThatLeaves(t *testing.T) {
	for what, leaves := range map[string]func(b *writeBench){
		"a rename":   func(b *writeBench) { b.renames(program(1), "d/a", "a", "") },
		"a deletion": func(b *writeBench) { b.removes(program(1), "d/a", "") },
	} {
		t.Run(what, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("d/a", "old")
				b.names("d")
				told := b.writeSteps.told
				b.writeSteps.set(func() {
					b.writeSteps.told = func(is changes.News) {
						b.writeSteps.set(func() { b.writeSteps.told = told })
						b.saves(program(2), "d/b", "new")
						told(is)
					}
				})
				leaves(b)
				err := b.db.Read(t.Context(), func(tx *sql.Tx) error {
					c, _, err := changes.At(tx, wire.Location{Connection: "c_1", Path: "d/b"})
					b.is("its neighbours", c.Neighbours, []string(nil))
					return err
				})
				if err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A program deletes a file through one folder while another one writes to it through a second one. The core hears that the row is gone before
// the deletion has returned. What is written then goes with the last close, and never to the server.
func TestWriteWhileItIsDeleted(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/", "")
		f := b.mustOpen(program(1), "docs/part", toSave)
		b.writes(f, "one", 0)
		told := b.writeSteps.told
		b.writeSteps.set(func() {
			b.writeSteps.told = func(is changes.News) {
				told(is)
				b.writes(f, "two", 3)
			}
		})
		docs := b.volume("docs")
		if err := docs.Remove(t.Context(), docs.Root(), "part", program(2)); err != nil {
			t.Fatal(err)
		}
		b.writes(f, "three", 6)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string(nil))
		b.is("changes", b.rows(), []string(nil))
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// A program deletes a file, and has to wait for the server. Meanwhile something else gets the place, and then the deletion is refused. So the
// open file of another program has lost its place, but nobody has deleted it. What is written to it is at the server in the end, whenever
// that was.
func TestWriteWhileADeletionIsRefused(t *testing.T) {
	loses := map[string]func(b *writeBench){
		"a rename": func(b *writeBench) { b.renames(program(3), "tmp", "a.txt", "") },
		"somebody else": func(b *writeBench) {
			b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
			time.Sleep(10 * time.Second)
			b.mustOpen(program(3), "a.txt", toChange).Close()
		},
	}
	for who, loses := range loses {
		for _, when := range []string{"before the refusal", "after a flush", "after the refusal"} {
			t.Run(who+", "+when, func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.put("a.txt", "old")
					b.saves(program(3), "tmp", "new")
					f := b.mustOpen(program(1), "a.txt", toChange)
					goesOn := func() {
						b.writes(f, "O", 0)
						if when == "before the refusal" {
							b.closes(f)
						} else if err := f.Flush(); err != nil {
							t.Error(err)
						}
					}
					refused := wire.Errorf(wire.CodeRemoteUnreachable, "no connection")
					b.writeSteps.set(func() {
						b.shut = refused
						b.before = func() {
							b.writeSteps.set(func() { b.shut = nil })
							loses(b)
							if when != "after the refusal" {
								goesOn()
							}
						}
					})
					b.removes(program(2), "a.txt", wire.CodeRemoteUnreachable)
					if when == "after the refusal" {
						goesOn()
					}
					if when != "before the refusal" {
						b.closes(f)
					}
					time.Sleep(changes.Settle)
					sent := b.send()
					if i := slices.IndexFunc(sent, func(path string) bool { return strings.HasPrefix(path, "a (conflict ") }); i < 0 || b.at(sent[i]) != "Old" {
						t.Errorf("sent %q", sent)
					}
					b.is("the spool", len(b.spool.Files()), 0)
				})
			})
		}
	}
}

// The server has deleted the file, and before anybody here knows that, a third program looks for it and makes a new one with its name. What is
// written to the old one goes with its last close all the same.
func TestWriteAfterADeletionThatIsKnownLate(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		f := b.mustOpen(program(1), "a.txt", toChange)
		b.writeSteps.set(func() {
			told := b.writeSteps.told
			b.writeSteps.told = func(is changes.News) {
				b.writeSteps.set(func() { b.writeSteps.told = told })
				_, err := b.opens(program(3), "a.txt", toChange)
				b.fails("an open", err, wire.CodePathNotFound)
				told(is)
			}
		})
		b.removes(program(2), "a.txt", "")
		b.saves(program(3), "a.txt", "new")
		b.writes(f, "O", 0)
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string{"a.txt"})
		b.is("the server", b.at("a.txt"), "new")
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// A program deletes a file, and has looked at it before another one has opened it. That one begins to write when the server has done the deletion and
// nobody here knows it yet. It was deleted all the same, and nothing else has its place, so there is no conflict.
func TestWriteToAFileThatIsJustGone(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("a.txt", "old")
		var f File
		done := make(chan bool)
		b.writeSteps.set(func() {
			told := b.writeSteps.told
			b.before = func() { f = b.mustOpen(program(1), "a.txt", toChange) }
			b.writeSteps.told = func(is changes.News) {
				b.writeSteps.set(func() { b.writeSteps.told = told })
				go func() {
					defer close(done)
					b.writes(f, "O", 0)
				}()
				time.Sleep(time.Second)
				told(is)
			}
		})
		b.removes(program(2), "a.txt", "")
		<-done
		b.closes(f)
		time.Sleep(changes.Settle)
		b.is("sent", b.send(), []string(nil))
		b.is("changes", b.rows(), []string(nil))
		b.is("the spool", len(b.spool.Files()), 0)
	})
}

// While a program deletes a file, somebody else has put another one there, which a third program opens to write. So the open file of the first
// one loses its place, but nobody has deleted it. The same if the deletion is refused, and the file loses its place later.
func TestWriteAfterADeletionOfAnother(t *testing.T) {
	for _, when := range []string{"meanwhile", "later"} {
		t.Run(when, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("a.txt", "old")
				f := b.mustOpen(program(1), "a.txt", toChange)
				loses := func() {
					b.put("a.txt", "theirs").mtime = new(time.Now().Add(-time.Minute))
					time.Sleep(time.Minute)
					b.mustOpen(program(3), "a.txt", toChange).Close()
				}
				refused := wire.Errorf(wire.CodeInUse, "a transfer works there")
				if when == "meanwhile" {
					b.writeSteps.set(func() { b.before = loses })
				} else {
					b.writeSteps.set(func() { b.shut = refused })
				}
				err := b.Remove(t.Context(), b.Root(), "a.txt", program(2))
				if when == "later" {
					b.fails("the deletion", err, wire.CodeInUse)
					b.writeSteps.set(func() { b.shut = nil })
					loses()
				}
				b.writes(f, "O", 0)
				b.closes(f)
				time.Sleep(changes.Settle)
				if sent := b.send(); len(sent) != 1 || !strings.HasPrefix(sent[0], "a (conflict ") || b.at(sent[0]) != "Old" {
					t.Errorf("sent %q", sent)
				}
			})
		})
	}
}

// A program begins a file in a folder at the moment in which that gets another name or is deleted. The server has done it already, and here
// nobody knows it yet, or the program has looked before. It has to look again, or its file would wait for ever for a folder that is gone.
func TestWriteIntoAFolderThatLeaves(t *testing.T) {
	begins := map[string]func(b *writeBench, d Node) error{
		"a new file": func(b *writeBench, d Node) error {
			_, err := b.Create(b.Context(), d, "new", toSave, program(1))
			return err
		},
		"a file that was never sent": func(b *writeBench, d Node) error {
			return b.Writable.Rename(b.Context(), b.Root(), "tmp", d, "other", false, program(1))
		},
		"a file that is gone at the server": func(b *writeBench, d Node) error {
			return b.Writable.Rename(b.Context(), b.Root(), "gone", d, "other", false, program(1))
		},
	}
	for what, begins := range begins {
		for _, how := range []string{"a rename", "a deletion"} {
			for _, when := range []string{"before it is known", "after a look"} {
				t.Run(what+", "+how+", "+when, func(t *testing.T) {
					writeTest(t, func(t *testing.T, b *writeBench) {
						b.put("d/", "")
						b.put("gone", "old")
						b.saves(program(1), "gone", "text")
						b.saves(program(1), "tmp", "text")
						b.coreServer.goes("gone", false)
						d, told := b.folder("d"), b.writeSteps.told
						b.names("d")
						leaves := func() {
							if how == "a rename" {
								b.renames(program(2), "d", "e", "")
							} else if err := b.RemoveFolder(t.Context(), b.Root(), "d", Program{}); err != nil {
								t.Error(err)
							}
							time.Sleep(time.Nanosecond)
						}
						if when == "after a look" {
							b.asked = leaves
							b.fails("the file", begins(b, d), wire.CodeChanged)
						} else {
							ended := make(chan error, 1)
							b.writeSteps.set(func() {
								b.writeSteps.told = func(is changes.News) {
									go func() { ended <- begins(b, d) }()
									time.Sleep(5 * time.Second)
									told(is)
								}
							})
							leaves()
							b.fails("the file", <-ended, wire.CodeChanged)
						}
						b.is("changes", b.rows(), []string{"settling gone", "settling tmp"})
						if how == "a rename" {
							b.saves(program(1), "e/new", "text")
						}
					})
				})
			}
		}
	}
}

// The other way round: a program takes a file out of the folder that leaves, and the server has nothing of the file any more. It hears that the file
// is at another place, or it would believe that the file has the new name.
func TestWriteOutOfAFolderThatLeaves(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("d/a", "old")
		b.saves(program(1), "d/a", "text")
		b.coreServer.goes("d/a", false)
		time.Sleep(time.Second) // or the last list would be as new as the next one
		d := b.folder("d")
		b.asked = func() { b.renames(program(2), "d", "e", "") }
		b.fails("the rename", b.Writable.Rename(t.Context(), d, "a", b.Root(), "b", false, program(1)), wire.CodeChanged)
		b.is("changes", b.rows(), []string{"settling e/a"})
		b.renames(program(1), "e/a", "b", "")
		b.is("changes", b.rows(), []string{"settling b"})
	})
}

// As long as the queue has not begun to give a folder another name, such as while it waits for a file that is just being sent from there, programs
// begin files in it as before, and those go along. If the server refuses the new name, the folder stays, and so does everything in it, also
// what has begun at the last moment.
func TestWriteIntoAFolderThatStays(t *testing.T) {
	for _, when := range []string{"before the queue has begun", "while the server works"} {
		for _, isRefused := range []bool{true, false} {
			if when == "while the server works" && !isRefused {
				continue // that is TestWriteIntoAFolderThatLeaves
			}
			t.Run(fmt.Sprint(when, ", refused: ", isRefused), func(t *testing.T) {
				writeTest(t, func(t *testing.T, b *writeBench) {
					b.put("d/log", "old\n")
					b.saves(program(1), "tmp", "text")
					b.names("d")
					saves := func() {
						b.saves(program(1), "d/one", "one")
						b.saves(program(1), "d/two", "two")
						b.appends(program(1), "d/log", "new\n")
						b.renames(program(1), "tmp", "d/three", "")
					}
					done, folder, want := make(chan bool), "e", wire.Code("")
					if isRefused {
						folder, want = "d", wire.CodeExists
					}
					refuses := func() {
						if isRefused {
							b.put("e", "somebody else")
						}
					}
					b.writeSteps.set(func() {
						if when == "while the server works" {
							b.leaves = func() {
								go func() {
									defer close(done)
									saves()
								}()
								time.Sleep(time.Second)
								refuses()
							}
							return
						}
						b.before = func() {
							defer close(done)
							begin := time.Now()
							saves()
							if took := time.Since(begin); took > time.Millisecond {
								t.Errorf("the programs have waited for %v", took)
							}
							refuses()
						}
					})
					b.renames(program(2), "d", "e", want)
					<-done
					time.Sleep(changes.Settle)
					b.is("sent", b.send(), []string{folder + "/log", folder + "/one", folder + "/three", folder + "/two"})
					b.is("the log", b.at(folder+"/log"), "old\nnew\n")
					b.is("changes", b.rows(), []string(nil))
				})
			})
		}
	}
}

// A file has lost its place while a program writes to it, and then its folder gets another name. The file of the conflict is made in the folder
// all the same, also at the moment in which the server knows the new name and nobody here does.
func TestWriteAConflictInARenamedFolder(t *testing.T) {
	for _, when := range []string{"before it is known", "later"} {
		t.Run(when, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("d/", "")
				f := b.mustOpen(program(1), "d/a", toSave)
				b.writes(f, "slow", 0)
				b.saves(program(2), "d/tmp", "new")
				b.renames(program(2), "d/tmp", "d/a", "")
				done, told := make(chan bool), b.writeSteps.told
				goesOn := func() {
					b.writes(f, " and long", 4)
					b.closes(f)
					close(done)
				}
				if when == "later" {
					b.renames(program(3), "d", "e", "")
					goesOn()
				} else {
					b.writeSteps.set(func() {
						b.writeSteps.told = func(is changes.News) {
							go goesOn()
							time.Sleep(time.Second)
							told(is)
						}
					})
					b.renames(program(3), "d", "e", "")
					b.writeSteps.set(func() { b.writeSteps.told = told })
				}
				<-done
				time.Sleep(changes.Settle)
				if sent := b.send(); len(sent) != 2 || b.at("e/a") != "new" || !strings.HasPrefix(sent[1], "e/a (conflict ") || b.at(sent[1]) != "slow and long" {
					t.Errorf("sent %q", sent)
				}
			})
		})
	}
}

// While a list is on its way, a program closes a file for everybody else. The list does not bring the old permissions back, or an editor would
// give them to the next version. What it says about the size counts.
func TestWriteModeWhileAListComes(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		b.put("docs/letter", "text").mode = 0o644
		n := b.mustFind("docs/letter")
		time.Sleep(10 * time.Second)
		b.set(func() {
			b.files["docs/letter"].data = []byte("a longer text")
			b.underway = func(call string) {
				if call == "list docs" {
					b.set(func() { b.underway = nil })
					time.Sleep(200 * time.Millisecond)
				}
			}
		})
		go b.names("docs")
		time.Sleep(100 * time.Millisecond)
		if err := b.Writable.SetMode(t.Context(), n, 0o600, program(1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		lists := b.count("list docs")
		b.is("what programs see", b.mode("docs/letter"), fs.FileMode(0o600))
		b.is("the size", b.mustFind("docs/letter").Size, int64(len("a longer text")))
		b.is("how often it was listed since", b.count("list docs"), lists)
		b.saves(program(1), "docs/letter", "mine")
		b.is("the next version", b.modeOfRow("docs/letter"), "600, base")

		b.put("docs/letter", "text").mode = 0o644 // by somebody else
		time.Sleep(changes.Longest)
		b.send()
		time.Sleep(changes.Longest)
		b.is("what somebody else has said since", b.mode("docs/letter"), fs.FileMode(0o644))
	})
}

// The answer to a question about one name is on its way while another program deletes the file, or gives it another name. The old name does not
// come back into the folder.
func TestWriteWhileALookComes(t *testing.T) {
	for next, want := range map[string][]string{"a deletion": {"other"}, "a rename": {"b.txt", "other"}, "other permissions": {"a.txt", "other"}} {
		t.Run(next, func(t *testing.T) {
			writeTest(t, func(t *testing.T, b *writeBench) {
				b.put("docs/a.txt", "a").mode = 0o644
				b.put("docs/other", "other")
				n := b.mustFind("docs/a.txt")
				b.set(func() {
					b.underway = func(string) {
						b.set(func() { b.underway = nil })
						time.Sleep(10 * time.Millisecond)
						switch next {
						case "a deletion":
							b.removes(program(2), "docs/a.txt", "")
						case "a rename":
							b.renames(program(2), "docs/a.txt", "docs/b.txt", "")
						default:
							if err := b.Writable.SetMode(t.Context(), n, 0o600, program(2)); err != nil {
								t.Error(err)
							}
						}
					}
				})
				f, err := b.OpenFor(t.Context(), n, toChange, program(1))
				if next == "other permissions" {
					if err != nil {
						t.Fatal(err)
					}
					b.is("the next version", b.modeOfRow("docs/a.txt"), "600, base")
					b.closes(f)
				} else {
					b.fails("the open", err, wire.CodePathNotFound)
				}
				lists := b.count("list docs")
				names, err := b.names("docs")
				if slices.Sort(names); err != nil {
					t.Error(err)
				}
				b.is("the folder", names, want)
				b.is("how often it was listed since", b.count("list docs"), lists)
			})
		})
	}
}

// A program gives the file that it has just closed other permissions and another name. On a slow disk that can take longer than the queue
// waits, which must not send the file under its first name.
func TestWriteHoldsTheQueue(t *testing.T) {
	writeTest(t, func(t *testing.T, b *writeBench) {
		p := program(1)
		b.put("a.txt", "old")
		b.saves(p, "tmp", "new")
		n := b.mustFind("tmp")
		held := 0
		b.common.writes.hears(func(...int64) { b.writeSteps.set(func() { held = b.held - b.freed }) })
		for what, do := range map[string]func() error{
			"the time":        func() error { return b.Writable.SetTime(t.Context(), n, time.Now().Add(-time.Hour), p) },
			"the permissions": func() error { return b.Writable.SetMode(t.Context(), n, 0o600, p) },
		} {
			if err := do(); err != nil || held != 1 {
				t.Errorf("%s: held %d times, %v", what, held, err)
			}
			held = 0
		}
		b.renames(p, "tmp", "a.txt", "")
		b.is("the new name: held", held, 1)
		b.is("held at the end", b.held-b.freed, 0)
	})
}

// Programs add lines to the same few files, through two folders and at the same time, which the model of TestWriteModel never lets them do.
// Others give the files or their folder another name, open them without writing, or change who can use them. The answers of the server and the news of the
// queue come late. Every line is at the server in the end, and no program gets an error that it could not get on a disk.
// FILEBRIDGE_MODEL_RUNS and FILEBRIDGE_MODEL_FIRST are as for TestWriteModel.
func TestWriteLines(t *testing.T) {
	t.Parallel()
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_RUNS"), "20"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := strconv.ParseUint(cmp.Or(os.Getenv("FILEBRIDGE_MODEL_FIRST"), "0"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(runs) {
		seed += first
		t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { writeLines(t, newWriteBench(t), seed) })
		})
	}
}

func writeLines(t *testing.T, b *writeBench, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 0))
	b.put("d/a", strings.Repeat("a line\n", 5000)).mode = 0o644
	b.set(func() { b.delay, b.speed = 20*time.Millisecond, 100_000 })
	late := make(chan changes.News, 10_000)
	defer close(late)
	b.writeSteps.set(func() { b.writeSteps.told = func(news changes.News) { late <- news } })
	go func() {
		random := rand.New(rand.NewPCG(seed, 100))
		for news := range late {
			time.Sleep(time.Duration(random.IntN(1000)) * time.Millisecond)
			b.common.writes.told(news)
		}
	}()
	var mu sync.Mutex
	var lines []string
	volumes := []Writable{b.Writable, b.volume("d")}
	var all sync.WaitGroup
	for i := range 6 {
		random := rand.New(rand.NewPCG(seed, uint64(i+1)))
		w, by := volumes[i%2], program(i+1)
		folder := w.Root()
		open := func(name string, how Access) (f File, err error) {
			for range 2 { // as the kernel does it
				var n Node
				if n, err = w.Look(t.Context(), folder, name); err == nil {
					f, err = w.OpenFor(t.Context(), n, how, by)
				} else if isCode(err, wire.CodePathNotFound) {
					f, err = w.Create(t.Context(), folder, name, how, by)
				}
				if !isCode(err, wire.CodeChanged) {
					break
				}
			}
			return f, err
		}
		all.Go(func() {
			for step := range 40 {
				time.Sleep(time.Duration(random.IntN(400)) * time.Millisecond)
				name, other := []string{"a", "b"}[random.IntN(2)], []string{"a", "b", "c"}[random.IntN(3)]
				if i%2 == 0 { // the others have only a volume with the folder d
					folder = Node{Path: []string{"d", "e"}[random.IntN(2)], Kind: wire.Folder}
				}
				var err error
				switch random.IntN(9) {
				case 0:
					err = w.Rename(t.Context(), folder, name, folder, other, true, by) // or the lines of the other one would go
				case 1:
					var n Node
					if n, err = w.Look(t.Context(), folder, name); err == nil {
						err = w.SetMode(t.Context(), n, []fs.FileMode{0o600, 0o644}[random.IntN(2)], by)
					}
				case 2:
					var f File
					if f, err = open(name, toChange); err == nil {
						time.Sleep(time.Duration(random.IntN(1000)) * time.Millisecond)
						err = f.Close()
					}
				case 3:
					err = b.Writable.Rename(t.Context(), b.Root(), "d", b.Root(), "e", true, by)
					if time.Sleep(time.Duration(random.IntN(400)) * time.Millisecond); err == nil {
						err = b.Writable.Rename(t.Context(), b.Root(), "e", b.Root(), "d", true, by)
					}
				default:
					var f File
					if f, err = open(name, toAppend); err != nil {
						break
					}
					time.Sleep(time.Duration(random.IntN(3)*300) * time.Millisecond)
					line := fmt.Sprintf("line %d of program %d", step, i)
					if _, _, err := f.Write(t.Context(), []byte(line+"\n"), AtEnd); err != nil {
						t.Errorf("%s: %v", line, err)
					} else if err = f.Flush(); err != nil {
						t.Errorf("%s: at the close, %v", line, err)
					} else {
						mu.Lock()
						lines = append(lines, line)
						mu.Unlock()
					}
					f.Close()
				}
				if code := wire.CodeOf(err); err != nil && !slices.Contains([]wire.Code{wire.CodeChanged, wire.CodePathNotFound, wire.CodeExists, wire.CodeInUse}, code) {
					t.Errorf("step %d of program %d: %v", step, i, err)
				}
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		all.Wait()
		cancel()
	}()
	for ctx.Err() == nil {
		time.Sleep(time.Duration(random.IntN(1500)) * time.Millisecond)
		b.send()
	}
	for range 3 {
		time.Sleep(changes.Longest)
		b.send()
	}
	time.Sleep(changes.Longest)
	var texts []string
	b.set(func() {
		for f := range maps.Values(b.files) {
			texts = append(texts, strings.Split(string(f.data), "\n")...)
		}
	})
	if len(lines) < 30 {
		t.Errorf("only %d lines were written", len(lines))
	}
	for _, line := range lines {
		if !slices.Contains(texts, line) {
			t.Errorf("%s is lost", line)
		}
	}
	b.is("changes", b.rows(), []string(nil))
	b.is("the spool", len(b.spool.Files()), 0)
}
