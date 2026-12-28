package queue

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/changes"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// While thousands of files wait to be sent, each new file and each sending asks what is in its way. That reads the deletions and renames of
// programs that have not ended, and neither what waits nor what was done in this hour.
func TestNewFileDoesNotReadWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		for i := range 5 {
			p.save(fmt.Sprint("waits ", i), "mine", nil)
		}
		time.Sleep(time.Minute)
		if n := p.count("SELECT count(*) FROM items WHERE how = 'copy' AND state = 'queued'"); n != 5 {
			t.Fatalf("%d files wait", n)
		}
		q, met := p.toSave(transfer{operation: wire.OperationVolume}, at(there, "new")), 0
		var plan []string
		p.do(func(tx *sql.Tx) (err error) {
			if err := q.others(tx, func(w work) error { met++; return nil }); err != nil {
				return err
			}
			plan, err = list(tx, func(row scanner) (text string, err error) { return text, row.Scan(new(int), new(int), new(int), &text) }, "EXPLAIN QUERY PLAN "+openSteps, "[]")
			return err
		})
		if met != 0 {
			t.Errorf("%d of them are read", met)
		}
		for _, step := range plan {
			if strings.Contains(step, " items ") && !strings.Contains(step, "INTEGER PRIMARY KEY") {
				t.Errorf("a step of the question: %s", step)
			}
		}
		p.files.set(func() { p.files.servers[there].down = nil })
		p.settled()
	})
}

// Somebody has paused the erase of a large trash, and copies thousands of files into a folder. To write down that they are to be sent takes no
// longer for that, because it is one transaction, and everybody else who saves waits for it. The same holds for each save, for the beginning of
// each sending and for each deletion. And a deletion does not read what waits.
func TestWhatWaitsHoldsUpNobody(t *testing.T) {
	allocates := func(do func()) uint64 { // each row that is read needs some, on a slow computer too
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		do()
		runtime.ReadMemStats(&after)
		return after.Mallocs - before.Mallocs
	}
	measure := func(waiting, erased int) (toSave, toTake, toDelete uint64) {
		synctest.Test(t, func(t *testing.T) {
			p := withPrograms(t)
			for _, path := range []string{"erased", "a", "pictures/beside", "sent/beside"} {
				p.put(there, path, "text")
			}
			const deletions = 5
			for i := range deletions {
				p.put(there, fmt.Sprint("b", i), "text")
			}
			if err := p.unlink("erased"); err != nil {
				t.Fatal(err)
			}
			p.settled()
			p.files.waiting("erase")
			tr := p.empty()
			if _, err := p.Pause(t.Context(), tr.ID); err != nil {
				t.Fatal(err)
			}
			p.exec(`WITH RECURSIVE numbers(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM numbers WHERE i < ?)
				INSERT INTO items (transfer, how, kind, source_connection, source_path, target_path, state)
				SELECT (SELECT n FROM transfers WHERE id = ?), 'erase', 'file', ?, 'old/.filebridge-trash/x/' || i, 'old/.filebridge-trash/x', 'queued' FROM numbers`, erased, tr.ID, there)
			toSave = allocates(func() {
				for i := range 5 {
					p.save(fmt.Sprint("sent/", i), "text", nil)
				}
				time.Sleep(changes.Settle + time.Second)
			})
			if n := p.count("SELECT count(*) FROM changes"); n != 0 {
				t.Fatalf("%d files were not sent", n)
			}
			p.files.before("put", func() error { time.Sleep(time.Hour); return nil })
			for i := range waiting {
				p.save(fmt.Sprint("pictures/", i), "text", nil, "beside")
			}
			toTake = allocates(func() { time.Sleep(changes.Settle + time.Second) })
			if n := p.count("SELECT count(*) FROM items WHERE how = 'copy' AND state = 'queued'"); n < waiting-4 {
				t.Fatalf("%d files wait", n)
			}
			if err := p.unlink("a"); err != nil { // the first one makes a transfer and a folder
				t.Fatal(err)
			}
			toDelete = math.MaxUint64
			for i := range deletions { // how often the queue looks for work meanwhile depends on the computer, so the least counts
				toDelete = min(toDelete, allocates(func() {
					if err := p.unlink(fmt.Sprint("b", i)); err != nil {
						t.Fatal(err)
					}
				}))
			}
		})
		return toSave, toTake, toDelete
	}
	_, _, one := measure(10, 1)
	saves, few, other := measure(1000, 1)
	savesMore, many, during := measure(1000, 1000)
	if other > 3*one {
		t.Errorf("a deletion allocates %d times, and %d while 1000 files wait", one, other)
	}
	if many > 2*few {
		t.Errorf("1000 files allocate %d times, and %d during a large erase", few, many)
	}
	if 2*savesMore > 3*saves || during > 3*other {
		t.Errorf("5 files that are saved and sent allocate %d times, and a deletion %d; during a large erase, that is %d and %d", saves, other, savesMore, during)
	}
}

// A server refuses one file each time, as if it had no connection left. That is the fault of the file as soon as nobody else is there, whatever
// programs save at another server meanwhile.
func TestServerIsFullForOneFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t, "c_2")
		p.files.failing("upload c_1:bad", 1000, wire.Errorf(wire.CodeRemoteUnreachable, "%w", wire.AboutServer{Err: errors.New("421 too many connections")}))
		p.files.before("put c_2", func() error { time.Sleep(20 * time.Second); return nil })
		p.save("bad", "bad", nil)
		for i := range 60 {
			var c changes.Change
			p.do(func(tx *sql.Tx) (err error) {
				c, err = changes.Begin(tx, changes.New{Volume: theVolume, At: at("c_2", fmt.Sprint(i)), File: "f", Empty: true})
				return err
			})
			p.whole(c.N, c.Next, "good")
		}
		time.Sleep(3 * time.Minute)
		if list := p.list(); len(list) < 10 || list[0] != "failed bad: remote_unreachable" {
			t.Errorf("%d are left, and the first is %q", len(list), list[0])
		}
		p.settled()
	})
}

// The disk with the spool goes away while the engine runs, and is back for the next one. Then the file is sent without a word of the user.
func TestSendWithTheContentAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := withPrograms(t)
		var gone map[string]*data
		p.files.set(func() { p.files.servers[there].down = errUnreachable })
		p.save("a.txt", "mine", nil)
		p.files.set(func() {
			gone, p.files.servers[wire.SpoolID].files = p.files.servers[wire.SpoolID].files, map[string]*data{}
			p.files.servers[there].down = nil
		})
		time.Sleep(10 * time.Minute)
		p.wantList("without the disk", "failed a.txt: remote_error")
		p.files.set(func() { p.files.servers[wire.SpoolID].files = gone })
		p.crashes()
		p.settled()
		p.wantServer("with the disk", map[string]string{"a.txt": "mine"})
		p.tidyAtLast(t)
	})
}
