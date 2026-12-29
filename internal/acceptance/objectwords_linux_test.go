package acceptance

import (
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// What people read about an object store, from the built program.

// To whoever knows mv from a shell, the target can be a new name. It must not become a folder with the file in it.
func TestMoveToANameThatIsNotThere(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := kind.on(start(t))
			b.put("report.txt", "holiday/a.jpg", "empty/", "docs/b.txt")
			at := func(path string) string { return b.connection + ":" + path }
			before := b.versions()
			for _, move := range [][3]string{
				{"report.txt", "report-2026.txt", `there is no folder "report-2026.txt"`},
				{"holiday", "nowhere", `there is no folder "nowhere"`},
				{"holiday/a.jpg", "docs/b.txt", `"docs/b.txt" is a file`},
			} {
				b.wantSaid(1, []string{"mv", at(move[0]), at(move[1])}, "the target cannot be used: "+move[2], "To give something a new name, use: ", " rename PATH NAME")
			}
			b.wantVersions(before)
			now := b.objects()
			b.wantSaid(0, []string{"mv", at("report.txt"), at("empty")}, "Moved to "+at("empty")+": 1")
			b.wantSaid(0, []string{"mv", at("holiday"), at("docs")}, "Moved to "+at("docs")+": 1")
			b.wantSaid(0, []string{"mv", at("docs/b.txt"), at("")}, "Moved to "+at("")+": 1")
			now = now.after(t, nil, rename{"report.txt", "empty/report.txt"}, rename{"holiday", "docs/holiday"}, rename{"docs/b.txt", "b.txt"})
			b.wantObjects(now)
			// The folder went with its only file. It comes back all the same.
			b.wantSaid(0, []string{"rm", at("docs/holiday")})
			b.wantSaid(0, []string{"trash", "restore", b.inTrash("docs/holiday")[0].ID}, "Put back: 1")
			b.wantObjects(now)
		})
	}
}

// A folder goes with the last thing in it. Whoever moves that back reads how to make the folder again, and does it.
func TestMoveTheLastThingBack(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := kind.on(start(t))
			b.put("home/one/a.jpg", "two/b.jpg")
			at := func(path string) string { return b.connection + ":" + path }
			one := "home/one" // the folder above it goes too, and need not be made
			b.wantSaid(0, []string{"mv", at(one + "/a.jpg"), at("two")}, "Moved to "+at("two")+": 1")
			before := b.versions()
			said := b.wantSaid(1, []string{"mv", at("two/a.jpg"), at(one)}, `the target cannot be used: there is no folder "home/one"`, "To make the folder, use: ", " mkdir "+at(one)+"\nTry the failed entries again with: ")
			b.wantVersions(before)
			_, id, _ := strings.Cut(said, " transfers retry ")
			id, _, _ = strings.Cut(id, "\n")
			b.wantSaid(0, []string{"mkdir", at(one)})
			b.wantSaid(0, []string{"transfers", "retry", id})
			b.await(id, "moved back", func(got wire.Transfer) bool { return got.State == wire.TransferFinished && got.Files.Done == 1 })
			// The folder has a marker of its own by now, so it stays.
			b.wantSaid(0, []string{"mv", at(one + "/a.jpg"), at("two")}, "Moved to "+at("two")+": 1")
			b.wantSaid(0, []string{"mv", at("two/a.jpg"), at(one)}, "Moved to "+at(one)+": 1")
		})
	}
}

// When the originals go, nothing can be given up any more. The commands say that, and how to put everything back.
func TestTooLateToCancelInAnObjectStore(t *testing.T) {
	t.Parallel()
	const tooLate = "It cannot be given up any more: resume and cancel both finish it."
	for _, kind := range kindsOfBuckets[:2] {
		for _, operation := range []wire.Operation{wire.OperationMove, wire.OperationDelete} {
			t.Run(string(operation)+" "+kind.name, func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(30)
				j := b.prepareJob(kind, operation)
				h := b.hold(1, j.isRemoval())
				if operation == wire.OperationMove {
					j.id = b.rename(b.sources("home/photos")[0], "pictures")
				} else {
					j.id = b.remove(b.sources("home/photos")...)
				}
				select {
				case <-h.reached:
				case <-time.After(2 * time.Minute):
					t.Fatal("no original goes")
				}
				back := []string{"rename", b.connection + ":home/pictures", "photos"}
				if operation == wire.OperationDelete {
					back = []string{"transfers", "restore", j.id}
				}
				b.wantSaid(0, []string{"transfers", "pause", j.id}, tooLate, strings.Join(back, " "))
				said := b.wantSaid(0, []string{"transfers", "cancel", j.id}, j.id+": cancelled, being finished", "It was too late to give it up, so filebridge finishes it.", strings.Join(back, " "))
				if strings.Contains(said, "transfers cancel") {
					t.Errorf("a cancellation is offered once more: %s", said)
				}
				h.letGo()
				b.await(j.id, "finished all the same", func(got wire.Transfer) bool {
					return got.State == wire.TransferCancelled && got.Files.Done == 1 && got.Objects == nil
				})
				b.wantSaid(0, back)
				b.wantObjects(j.before)
			})
		}
	}
}

// Of two folders, one is in the trash and the other one on its way. Nothing comes back before both are there: otherwise the way
// back would bring one of them, and say that all is done.
func TestNothingComesBackTooEarly(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := kind.on(start(t))
			b.put("v1/a.jpg", "v2/b.jpg")
			before := b.objects()
			h := b.hold(2, (&job{bucket: b, kind: kind, operation: wire.OperationDelete}).isRemoval())
			id := b.remove(b.sources("v1", "v2")...)
			select {
			case <-h.reached:
			case <-time.After(2 * time.Minute):
				t.Fatal("the second folder does not go")
			}
			b.await(id, "half of it gone", func(got wire.Transfer) bool { return got.Files.Done == 1 })
			entry := b.trash()[0].ID
			for _, step := range []string{"", "pause", "cancel"} {
				args := []string{"transfers", id}
				if step != "" {
					args = []string{"transfers", step, id}
				}
				b.wantSaid(0, args, "Afterwards, put it back with: ")
				for _, back := range [][]string{{"transfers", "restore", id}, {"trash", "restore", entry}} {
					b.wantSaid(1, back, "nothing of this deletion can be put back yet, because ")
				}
			}
			h.letGo()
			b.await(id, "all of it gone", func(got wire.Transfer) bool { return got.Files.Done == 2 && got.Objects == nil })
			b.wantSaid(0, []string{"transfers", "restore", id}, "Put back: 2")
			b.wantObjects(before)
		})
	}
}

// After a restart, a deletion of the engine before can still arrive. Whoever looks reads for how long filebridge waits, why, and
// that nothing is lost.
func TestWaitingAfterARestart(t *testing.T) {
	t.Parallel()
	for _, kind := range kindsOfBuckets[:2] {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			b := kind.on(start(t))
			b.fillFor(30)
			j := b.prepareJob(kind, wire.OperationDelete)
			h := b.hold(1, j.isRemoval())
			j.id = b.remove(b.sources("home/photos")...)
			select {
			case <-h.reached:
			case <-time.After(2 * time.Minute):
				t.Fatal("nothing goes")
			}
			b.stop(syscall.SIGKILL)
			h.letGo()
			b.launch()
			const why = "filebridge waits for about two minutes, because the service can still be at work on the last request; nothing is lost: what has left its place is in the trash, and the rest follows"
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
				got := b.transfer(http.MethodGet, j.id, "")
				if got.Reason != nil && got.Reason.Message == why {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("it says %s, %+v", summary(got), got.Reason)
				}
			}
			b.wantSaid(0, []string{"transfers", j.id}, "waiting: "+why)
		})
	}
}

// If the service does not say how much something is, that can be as much as anything.
func TestQuestionWithoutASizeInAnObjectStore(t *testing.T) {
	t.Parallel()
	b := inBucket(start(t), func(s *s3test.Switches) { s.Denies = []string{"s3:ListBucket"} })
	b.put("photos/a.jpg")
	before := b.versions()
	for _, args := range [][]string{{"rm", b.connection + ":photos"}, {"rename", b.connection + ":photos", "pictures"}} {
		said, code := b.asked("n", args...)
		if code != 1 {
			t.Errorf("%q: code %d after a no", args, code)
		}
		wantTexts(t, strings.Join(args, " "), said, `Nobody knows how much "photos" has: `, "That can be very many requests, and it can charge for them.", "Go on? [y/N]")
		if strings.Contains(said, "operation error") {
			t.Errorf("%q: %s", args, said)
		}
	}
	b.wantVersions(before)
}
