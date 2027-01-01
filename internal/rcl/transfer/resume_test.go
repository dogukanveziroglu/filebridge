package transfer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/object"
)

func init() {
	rcl.FlushEvery = 200 * time.Microsecond
	grainOfTimes, grainOfLists = 0, 0
}

// persistent copies a file as the queue does: what a try has left is written down, and the next one goes on with it.
type persistent struct {
	t     testing.TB
	files *Files
	u     queue.Upload
	half  *queue.Half // as in the database
	// tries counts the calls, resumed those that have gone on, and anew those that could not.
	tries, resumed, anew int
	why                  []string
	between              func(try int) // before each call
	wants                wire.Code     // of each try that fails, or ""
	say                  func(queue.Progress)
	ctx                  context.Context
	opens, seals         password // of the source and of the target, or 0
	mu                   sync.Mutex
}

func newPersistent(t testing.TB, files *Files, from, to wire.Location) *persistent {
	k := &persistent{t: t, files: files, u: newUpload(t, files, from, to), ctx: t.Context()}
	k.say = k.progress
	return k
}

func (k *persistent) progress(p queue.Progress) {
	switch {
	case p.Half == nil:
	case !p.Half.GoesOn && p.Half.Size == 0 && p.Half.Parts == "":
		if k.half != nil {
			k.half.GoesOn = false
		}
	default:
		text, _ := json.Marshal(p.Half)
		k.half = &queue.Half{GoesOn: p.Half.GoesOn || k.half != nil && k.half.GoesOn}
		_ = json.Unmarshal(text, k.half)
	}
}

// try calls Upload once.
func (k *persistent) try() (queue.Receipt, error) {
	k.t.Helper()
	k.tries++
	u := k.u
	if u.Half = (&queue.Half{}); k.half != nil {
		u.Half = new(*k.half)
	}
	seen, err := k.files.Stat(k.t.Context(), u.Source)
	if err != nil {
		return queue.Receipt{}, err
	}
	k.u.Seen, u.Seen = seen, seen
	if u.Half.GoesOn {
		k.resumed++
	}
	if k.opens != 0 || k.seals != 0 {
		u.Turn = turn(k.opens, k.seals)
	}
	before := k.half
	r, err := k.files.Upload(k.ctx, u, func(p queue.Progress) { // which can be called twice at a time
		k.mu.Lock()
		defer k.mu.Unlock()
		k.say(p)
	})
	if err == nil {
		return r, nil
	}
	// The call can still be at work, and what it says then counts too.
	eventually(k.t, "the call goes on", func() bool { return !k.files.isBusy(u.Item) })
	if again, ok := errors.AsType[queue.BeginsAnew](err); ok {
		k.anew++
		k.why = append(k.why, again.Why)
		if k.half.Size != before.Size {
			k.t.Errorf("a try that could not go on has left something: %+v", k.half)
		}
		k.half.GoesOn = false
	}
	if k.half == nil || !k.half.GoesOn { // nobody goes on with it, so it goes
		u.Half = k.half
		retry(k.t, func() error { return k.files.Discard(k.t.Context(), u) })
		k.u.Item, k.half = fmt.Sprintf("i%d", number.Add(1)), nil
	}
	return r, err
}

// finish tries until the file is there.
func (k *persistent) finish(most int) {
	k.t.Helper()
	for try := range most {
		if k.between != nil {
			k.between(try)
		}
		r, err := k.try()
		if err != nil {
			k.t.Logf("try %d: %v", try, err)
			if k.wants != "" && wire.CodeOf(err) != k.wants {
				k.t.Errorf("try %d has failed with %s, want %s", try, wire.CodeOf(err), k.wants)
			}
			continue
		}
		u := k.u
		u.Half = k.half
		if err := k.files.Commit(k.t.Context(), u, r); err != nil {
			k.t.Fatal(err)
		}
		return
	}
	k.t.Fatalf("the copy is not there after %d tries", most)
}

// A line that breaks again and again, also while the next try looks at what is there. Each try but that brings the copy further, and nothing is sent twice but
// for what was on its way, and what is compared: two megabytes for each try. Each time the server is away, and nobody says that a file has changed.
func TestGoesOnAfterABrokenLine(t *testing.T) {
	const size, breaks = 24 << 20, 3
	content := bytesOf(size)
	for name, start := range map[string]func(t testing.TB) *target{
		"sftp":    func(t testing.TB) *target { g, _ := sftpServer(t, testssh.Config{HasSums: true}); return g },
		"openssh": func(t testing.TB) *target { return openSSH(t, nil) },
		"smb":     func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"ftp":     func(t testing.TB) *target { return ftpServer(t, ftpConfig{hasSizes: true}) },
		"webdav":  func(t testing.TB) *target { return webDAV(t, nil) },
		"s3": func(t testing.TB) *target {
			g, _ := objectStore(t, map[string]string{"chunk_size": "5Mi", "upload_cutoff": "5Mi", "upload_concurrency": "1"})
			return g
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, disk, files := start(t), localDisk(t), New(runtime)
			l := theLine(t, g)
			l.isNarrow.Store(name == "ftp") // where nobody can say how much of a file to send
			breaksOff := func(try int) {
				switch {
				case try > breaks:
					l.breakAfter(0)
				case try == 1:
					l.breakAfter(overlap / 2)
				default:
					l.breakAfter(size / (breaks + 1))
				}
			}
			t.Run("download", func(t *testing.T) {
				g.write("film", content)
				k := newPersistent(t, files, g.at("film"), disk.at("copy"))
				k.between, k.wants = breaksOff, wire.CodeRemoteUnreachable
				down := l.down.Load()
				k.finish(3 * breaks)
				disk.wantFile(t, "copy", content)
				disk.wantNames(t, "copy")
				if down = l.down.Load() - down; k.resumed < breaks-1 || k.anew > 0 || down > size*2 {
					t.Errorf("%d of %d tries went on and %d began anew (%q), with %d bytes in all", k.resumed, k.tries, k.anew, k.why, down)
				}
			})
			if name == "ftp" || name == "webdav" {
				return
			}
			t.Run("upload", func(t *testing.T) {
				disk.write("film", content)
				k := newPersistent(t, files, disk.at("film"), g.at("copy"))
				k.between, k.wants = breaksOff, wire.CodeRemoteUnreachable
				up := l.up.Load()
				k.finish(3 * breaks)
				g.wantFile(t, "copy", content)
				if up = l.up.Load() - up; k.resumed < breaks-1 || k.anew > 0 || up > size*3/2 {
					t.Errorf("%d of %d tries went on and %d began anew (%q), with %d bytes in all", k.resumed, k.tries, k.anew, k.why, up)
				}
			})
		})
	}
}

// partsOfStore is an object store that takes a large file in parts, and how the parts went there.
func partsOfStore(t testing.TB) (*target, *s3test.Server) {
	g, server := objectStore(t, map[string]string{"chunk_size": "5Mi", "upload_cutoff": "5Mi", "upload_concurrency": "1"})
	storesOfParts.Store(g.id, server)
	return g, server
}

var storesOfParts sync.Map // the servers by the ids of the connections

// The store keeps what it has got of an upload. The next try sends only the parts that are missing, whichever these are, and each one that is there is the
// one that would be sent. After that, and after every end, nothing is left that costs money.
func TestGoesOnWithParts(t *testing.T) {
	const size = 23 << 20 // five parts
	content := bytesOf(size)
	for name, test := range map[string]struct {
		fails   []int // the parts that get no answer in the first try
		between func(g *target, server *s3test.Server, disk *target)
		sent    int // parts in the second try
		anew    bool
	}{
		"the last ones are missing": {fails: []int{4, 5}, sent: 2},
		"one between is missing":    {fails: []int{2}, sent: 4}, // rclone stops at the first error
		"a list has only two":       {fails: []int{5}, sent: 1, between: func(_ *target, s *s3test.Server, _ *target) { s.Set(func(o *s3test.Switches) { o.Page = 2 }) }},
		"nobody may list them": {fails: []int{4}, sent: 5, anew: true, between: func(_ *target, s *s3test.Server, _ *target) {
			s.Set(func(o *s3test.Switches) { o.RefusesListOfParts = true })
		}},
		"the source was changed":      {fails: []int{4}, sent: 5, anew: true, between: func(_ *target, _ *s3test.Server, disk *target) { disk.write("film", content+"!") }},
		"it was changed in secret":    {fails: []int{5}, sent: 2, between: func(_ *target, _ *s3test.Server, disk *target) { changeInSecret(t, disk, "film", 6<<20) }},
		"a rule has ended the upload": {fails: []int{4}, sent: 5, anew: true, between: func(_ *target, s *s3test.Server, _ *target) { s.EndUploads() }},
	} {
		t.Run(name, func(t *testing.T) {
			g, server := partsOfStore(t)
			disk, files := localDisk(t), New(runtime)
			disk.write("film", content)
			fails := true
			server.Fail(func(r s3test.Request) s3test.Fault {
				if number, _ := strconv.Atoi(r.HTTP.URL.Query().Get("partNumber")); fails && slices.Contains(test.fails, number) {
					return s3test.Denied
				}
				return s3test.None
			})
			k := newPersistent(t, files, disk.at("film"), g.at("copy"))
			if _, err := k.try(); err == nil {
				t.Fatal("the first try has worked")
			}
			if left := server.Unfinished(); len(left) != 1 || k.half == nil || k.half.Parts == "" || !k.half.GoesOn {
				t.Fatalf("after the first try the store has the uploads %q, and the half is %+v", left, k.half)
			}
			fails = false
			if test.between != nil {
				test.between(g, server, disk)
			}
			server.Requests()
			there := int64(0)
			k.say = func(p queue.Progress) { there = max(there, p.From); k.progress(p) }
			k.finish(3)
			now, _ := disk.read("film")
			g.wantFile(t, "copy", now)
			if sent := server.Requests()["UploadPart"]; sent != test.sent || (k.anew > 0) != test.anew {
				t.Errorf("%d parts were sent, want %d; it began anew: %q", sent, test.sent, k.why)
			}
			if want := int64(max(0, (4-test.sent)*5<<20)); there < want || test.sent == 5 && there > 0 {
				t.Errorf("%d bytes were there already, want %d", there, want)
			}
			if left := server.Unfinished(); len(left) != 0 {
				t.Errorf("the store still has the uploads %q", left)
			}
		})
	}
}

// failingPart makes a store refuse the parts with a number for as long as it is not 0.
func failingPart(server *s3test.Server, number *atomic.Int64) {
	server.Fail(func(r s3test.Request) s3test.Fault {
		if part, _ := strconv.Atoi(r.HTTP.URL.Query().Get("partNumber")); part > 0 && int64(part) == number.Load() {
			return s3test.Denied
		}
		return s3test.None
	})
}

// The parts of a try that was broken off are of no use if the copy gets there without them. Then they go, because nobody knows them any more after that.
func TestNoPartsStayBesideACopy(t *testing.T) {
	const size = 23 << 20
	content := bytesOf(size)
	for name, before := range map[string]func(g *target, server *s3test.Server, k *persistent){
		"somebody has put the same file there": func(_ *target, server *s3test.Server, _ *persistent) { server.Put("copy", content) },
		"somebody does while it goes on": func(_ *target, server *s3test.Server, _ *persistent) {
			server.Fail(func(r s3test.Request) s3test.Fault {
				if r.Operation == "CompleteMultipartUpload" {
					server.Put("copy", content)
				}
				return s3test.None
			})
		},
		"the user wants no parts any more": func(g *target, server *s3test.Server, k *persistent) {
			options := server.Options()
			options["upload_cutoff"] = "100Mi"
			k.u.Target.Connection = connect(t, "s3", s3test.Bucket, options)
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, server := partsOfStore(t)
			disk := localDisk(t)
			disk.write("film", content)
			var fails atomic.Int64
			fails.Store(4)
			failingPart(server, &fails)
			k := newPersistent(t, New(runtime), disk.at("film"), g.at("copy"))
			if _, err := k.try(); err == nil || len(server.Unfinished()) != 1 {
				t.Fatalf("%v, and the store has the uploads %q", err, server.Unfinished())
			}
			fails.Store(0)
			before(g, server, k)
			if _, err := k.try(); err != nil {
				t.Fatal(err)
			}
			g.wantFile(t, "copy", content)
			if left := server.Unfinished(); len(left) != 0 {
				t.Errorf("the store still has the uploads %q", left)
			}
		})
	}
}

// If the id of an upload cannot be written down, the queue ends the call, and nobody else would ever know of it.
func TestNoPartsStayThatNobodyKnows(t *testing.T) {
	g, server := partsOfStore(t)
	disk := localDisk(t)
	disk.write("film", bytesOf(11<<20))
	k := newPersistent(t, New(runtime), disk.at("film"), g.at("copy"))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	u, hasBegun := k.u, false
	u.Half = &queue.Half{}
	_, err := k.files.Upload(ctx, u, func(p queue.Progress) {
		if p.Half != nil && p.Half.Parts != "" {
			hasBegun = true
			stop()
		}
	})
	eventually(t, "the call goes on", func() bool { return !k.files.isBusy(u.Item) })
	if left := server.Unfinished(); err == nil || !hasBegun || len(left) != 0 {
		t.Errorf("%v, it has begun: %t, and the store still has the uploads %q", err, hasBegun, left)
	}
}

// All that the store has is there also while a try looks at it again, part by part. If it ends in the middle of that, the next one still knows of all of it.
func TestHalfInPartsStaysAsLargeAsItIs(t *testing.T) {
	const size, there = 33 << 20, 25 << 20
	g, server := partsOfStore(t)
	disk := localDisk(t)
	disk.write("film", bytesOf(size))
	var fails atomic.Int64
	fails.Store(6)
	failingPart(server, &fails)
	k := newPersistent(t, New(runtime), disk.at("film"), g.at("copy"))
	if _, err := k.try(); err == nil || k.half.Size != there {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	var stop context.CancelFunc
	k.ctx, stop = context.WithCancel(t.Context())
	k.say = func(p queue.Progress) {
		if p.From != 0 && p.From < there {
			t.Errorf("it goes on at %d", p.From)
		}
		if k.progress(p); p.Half != nil {
			stop()
		}
	}
	if _, err := k.try(); err == nil || k.half.Size != there {
		t.Errorf("%v, and of %d bytes the half has %d", err, there, k.half.Size)
	}
	k.ctx, k.say = t.Context(), k.progress
	fails.Store(0)
	k.finish(1)
}

// changeInSecret changes one byte of a file, and nothing that anybody could see without reading it.
func changeInSecret(t testing.TB, g *target, path string, at int64) {
	t.Helper()
	name := filepath.Join(g.root, path)
	info, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	_, err = f.ReadAt(b, at)
	b[0] ^= 1
	_, writeErr := f.WriteAt(b, at)
	if err := errors.Join(err, writeErr, f.Close(), os.Chtimes(name, info.ModTime(), info.ModTime())); err != nil {
		t.Fatal(err)
	}
}

// halvesRuns sets how many random copies TestHalvesModel makes for each way: FILEBRIDGE_HALVES_RUNS=200.
func halvesRuns(t testing.TB) int {
	runs, err := strconv.Atoi(cmp.Or(os.Getenv("FILEBRIDGE_HALVES_RUNS"), "3"))
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// TestHalvesModel breaks copies off at random moments, each time in another way, and does something to the source, to the half and to the name of the
// copy in between. Whatever happens, the name has nothing or the whole of what the source had during the last try, and no half is left at the end.
func TestHalvesModel(t *testing.T) {
	parts := func(t testing.TB) *target { g, _ := partsOfStore(t); return g }
	ways := []struct {
		name         string
		from, to     func(t testing.TB) *target
		opens, seals password
	}{
		{"disk to disk", func(t testing.TB) *target { return localDisk(t) }, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"sftp to disk", func(t testing.TB) *target { return openSSH(t, nil) }, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"smb to disk", func(t testing.TB) *target { return smbShare(t, "data", nil) }, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"ftp to disk", func(t testing.TB) *target { return ftpServer(t, ftpConfig{hasSizes: true}) }, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"webdav to disk", func(t testing.TB) *target { return webDAV(t, nil) }, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"s3 to disk", parts, func(t testing.TB) *target { return localDisk(t) }, 0, 0},
		{"disk to sftp", func(t testing.TB) *target { return localDisk(t) }, func(t testing.TB) *target { return openSSH(t, nil) }, 0, 0},
		{"disk to smb", func(t testing.TB) *target { return localDisk(t) }, func(t testing.TB) *target { return smbShare(t, "data", nil) }, 0, 0},
		{"disk to s3", func(t testing.TB) *target { return localDisk(t) }, parts, 0, 0},
		{"sftp to smb", func(t testing.TB) *target { return openSSH(t, nil) }, func(t testing.TB) *target { return smbShare(t, "data", nil) }, 0, 0},
		{"webdav to sftp", func(t testing.TB) *target { return webDAV(t, nil) }, func(t testing.TB) *target { return openSSH(t, nil) }, 0, 0},
		{"encrypted sftp to disk", func(t testing.TB) *target { return openSSH(t, nil) }, func(t testing.TB) *target { return localDisk(t) }, 1, 0},
		{"encrypted disk to smb", func(t testing.TB) *target { return localDisk(t) }, func(t testing.TB) *target { return smbShare(t, "data", nil) }, 1, 0},
		{"disk to encrypted sftp", func(t testing.TB) *target { return localDisk(t) }, func(t testing.TB) *target { return openSSH(t, nil) }, 0, 2},
		{"disk to encrypted s3", func(t testing.TB) *target { return localDisk(t) }, parts, 0, 2},
	}
	for number, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			from, to := way.from(t), way.to(t)
			went, anew, why := 0, 0, map[string]int{}
			for seed := range uint64(halvesRuns(t)) {
				m := &halvesModel{t: t, random: rand.New(rand.NewPCG(seed, uint64(number))), from: from, to: to, name: fmt.Sprint("film", seed), opens: way.opens, seals: way.seals, blocks: map[string][32]byte{}}
				m.run()
				went, anew = went+m.k.resumed, anew+m.k.anew
				for _, reason := range m.k.why {
					why[reason]++
				}
				if t.Failed() {
					t.Fatalf("seed %d: %s", seed, strings.Join(m.log, "; "))
				}
			}
			t.Logf("%d tries went on, and %d of them began anew: %v", went, anew, why)
		})
	}
}

type halvesModel struct {
	t        testing.TB
	random   *rand.Rand
	from, to *target
	name     string
	k        *persistent
	size     int
	content  string          // that the source has now
	had      map[string]bool // all that it ever had
	taken    bool            // somebody else has the name
	log      []string

	opens, seals password
	// blocks has what the target was seen to have of an encrypted file, by the random number and the place of each block. wasDamaged says that somebody
	// else has written into the half.
	blocks     map[string][32]byte
	wasDamaged bool
	isAnother  bool // the source is not that of the half
	mustGoOn   bool // what has happened is no reason to begin anew
}

// stored is the size of the whole copy at the target.
func (m *halvesModel) stored() int64 {
	if m.seals != 0 {
		return m.seals.size(int64(m.size))
	}
	return int64(m.size)
}

// save writes the source, and read reads the copy.
func (m *halvesModel) save() {
	m.isAnother = m.k != nil && m.k.half != nil
	content := m.content
	if m.opens != 0 {
		content = string(m.opens.seal([]byte(content), []byte(m.bytes(24))))
	}
	m.from.write(m.name, content)
}

func (m *halvesModel) read() (content string, found bool) {
	content, found = m.to.read(m.name)
	if m.seals != 0 && found {
		if plain, ok := m.seals.opened(content); ok {
			return plain, true
		}
	}
	return content, found
}

// neverTwice looks whether two contents were encrypted with one random number at the same place.
func (m *halvesModel) neverTwice() {
	if m.seals == 0 || m.to.root == "" || m.wasDamaged {
		return
	}
	all, _ := filepath.Glob(filepath.Join(m.to.root, "fb-*.partial"))
	for _, name := range all {
		content, err := os.ReadFile(name)
		if err != nil || len(content) < sealHead {
			continue
		}
		const stored = sealBlock + 16
		for i := 0; sealHead+(i+1)*stored <= len(content); i++ {
			key, block := fmt.Sprintf("%x %d", content[:sealHead], i), content[sealHead+i*stored:][:stored]
			if bytes.Contains(block, make([]byte, 100)) {
				continue // what the server has not got yet
			}
			sum := sha256.Sum256(block)
			if last, isKnown := m.blocks[key]; isKnown && last != sum {
				m.t.Errorf("the block %d was encrypted twice with one number", i)
			}
			m.blocks[key] = sum
		}
	}
}

func (m *halvesModel) note(format string, args ...any) {
	m.log = append(m.log, fmt.Sprintf(format, args...))
}

func (m *halvesModel) bytes(n int) string {
	b := make([]byte, n)
	for i := 0; i < n; i += 8 {
		var word [8]byte
		binary.LittleEndian.PutUint64(word[:], m.random.Uint64())
		copy(b[i:], word[:])
	}
	return string(b)
}

func (m *halvesModel) run() {
	m.size = 1<<20 + m.random.IntN(5<<20)
	if m.to.root == "" {
		m.size += 8 << 20 // more than one part
	}
	m.content = m.bytes(m.size)
	m.save()
	m.had = map[string]bool{}
	m.k = newPersistent(m.t, New(runtime), m.from.at(m.name), m.to.at(m.name))
	m.k.opens, m.k.seals = m.opens, m.seals
	for try := range 14 {
		if try > 0 && try < 12 {
			m.happens()
		}
		m.k.files = New(runtime) // it has started again, and knows only what was written down
		ctx, cancel := context.WithCancel(m.t.Context())
		stopsAt := int64(-1)
		if try < 9 && m.random.IntN(4) > 0 {
			stopsAt = m.random.Int64N(int64(m.size) + 1)
		}
		m.k.say = func(p queue.Progress) {
			m.k.progress(p)
			if stopsAt >= 0 && (p.Bytes >= stopsAt || p.State == wire.ItemVerifying) {
				cancel()
			}
		}
		m.k.ctx = ctx
		half := m.k.half
		r, err := m.k.try()
		cancel()
		m.neverTwice()
		if again, ok := errors.AsType[queue.BeginsAnew](err); ok && m.mustGoOn {
			m.t.Errorf("it begins anew, because %s", again.Why)
		}
		m.mustGoOn = false
		if m.k.half == nil {
			m.wasDamaged, m.isAnother = false, false
		}
		m.had[m.content] = true
		m.note("half %v, stop at %d: %v", sizeOfHalf(half), stopsAt, err)
		if errors.Is(err, queue.ErrExists) && m.taken {
			m.remove()
			m.taken = false
			continue
		}
		if m.taken && err == nil {
			m.t.Errorf("the copy has a name that somebody else has")
			return
		}
		if err != nil {
			is, found := m.read()
			if _, isDirect := storesOfParts.Load(m.to.id); found && isDirect && is != m.content && m.had[is] {
				m.taken = true // a store can end an upload after a pause, and the file is whole. See section 11 of docs/design/engine.md
			}
			if found && !m.taken && is != m.content {
				m.t.Errorf("after a try that has failed, %d bytes that nobody wants have the name", len(is))
				return
			}
			continue
		}
		u := m.k.u
		if err := m.k.files.Commit(m.t.Context(), u, r); err != nil {
			m.t.Error(err)
			return
		}
		if is, _ := m.read(); is != m.content {
			m.t.Errorf("the copy has %d bytes that are not those of the source", len(is))
		}
		if server, ok := storesOfParts.Load(m.to.id); ok {
			if left := server.(*s3test.Server).Unfinished(); len(left) > 0 {
				m.t.Errorf("the store still has the uploads %q", left)
			}
		}
		for _, name := range m.to.names(m.t) {
			if strings.HasPrefix(name, "fb-") {
				m.t.Errorf("%s is left", name)
			}
		}
		return
	}
	m.t.Error("the copy never got there")
}

// remove deletes what has the name of the copy.
func (m *halvesModel) remove() {
	if server, ok := storesOfParts.Load(m.to.id); ok {
		server.(*s3test.Server).Delete(m.name)
	} else if err := os.Remove(filepath.Join(m.to.root, m.name)); err != nil {
		m.t.Fatal(err)
	}
}

func sizeOfHalf(h *queue.Half) string {
	if h == nil {
		return "none"
	}
	return fmt.Sprintf("%d %v", h.Size, h.GoesOn)
}

// happens does something between two tries.
func (m *halvesModel) happens() {
	partial := ""
	if m.to.root != "" {
		if all, _ := filepath.Glob(filepath.Join(m.to.root, "fb-*.partial")); len(all) > 0 {
			partial = all[0]
		}
	}
	what := m.random.IntN(20)
	if what > 10 || what > 2 && partial == "" {
		return
	}
	info := func(name string) os.FileInfo {
		is, err := os.Stat(name)
		if err != nil {
			m.t.Fatal(err)
		}
		return is
	}
	change := func(name string, do func(f *os.File, size int64) error) {
		m.wasDamaged = true
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err == nil {
			err = errors.Join(do(f, info(name).Size()), f.Close())
		}
		if err != nil {
			m.t.Fatal(err)
		}
	}
	switch what {
	case 0:
		m.note("the source is another one")
		m.size += m.random.IntN(3) - 1
		m.content = m.bytes(m.size)
		m.save()
	case 1:
		if m.from.root == "" {
			return
		}
		m.note("the source is another one with the same time")
		name := filepath.Join(m.from.root, m.name)
		at := info(name).ModTime()
		m.content = m.bytes(m.size)
		m.save()
		if err := os.Chtimes(name, at, at); err != nil {
			m.t.Fatal(err)
		}
	case 2:
		if m.taken {
			return
		}
		m.note("somebody takes the name")
		m.to.write(m.name, "somebody else")
		m.taken = true
	case 3, 4:
		m.note("the server has lost the end of the half")
		change(partial, func(f *os.File, size int64) error { return f.Truncate(m.random.Int64N(size + 1)) })
	case 5, 6:
		m.note("the half has a hole")
		change(partial, func(f *os.File, size int64) error {
			if size == 0 {
				return nil
			}
			at := m.random.Int64N(size)
			_, err := f.WriteAt(make([]byte, min(m.random.Int64N(1<<20)+1, size-at)), at)
			return err
		})
	case 7:
		m.note("the half is gone")
		if err := os.Remove(partial); err != nil {
			m.t.Fatal(err)
		}
	case 9, 10:
		if m.wasDamaged || m.isAnother || m.k.half == nil || info(partial).Size() < m.k.half.Size {
			return
		}
		m.note("the disk has lost what it was not asked to keep")
		m.mustGoOn = true
		was := info(partial).Size()
		if err := os.Truncate(partial, m.k.half.Size); err != nil {
			m.t.Fatal(err)
		}
		if what == 10 { // and has the right size all the same
			if err := os.Truncate(partial, min(m.k.half.Size+int64(m.random.IntN(1<<20)), was)); err != nil {
				m.t.Fatal(err)
			}
		}
	case 8:
		m.note("the half has more behind it")
		change(partial, func(f *os.File, size int64) error {
			_, err := f.WriteAt([]byte(m.bytes(m.random.IntN(1<<20)+1)), size)
			return err
		})
	}
}

// Two contents never get the same random number. So a copy into an encrypted folder goes on only if everything that was encrypted before is the same
// again, also what is not in the half, and never after a crash.
func TestHalfIsEncryptedOnce(t *testing.T) {
	const size = 3 << 20
	content := bytesOf(size)
	for name, test := range map[string]struct {
		change func(h *queue.Half) (at int64) // in the source, which nobody can see. Below 0 it stays
		crash  bool
		why    string // that it begins anew, or "" if it goes on
	}{
		"nothing has changed":                   {func(*queue.Half) int64 { return -1 }, false, ""},
		"a byte in the half":                    {func(*queue.Half) int64 { return 5000 }, false, whySecretly},
		"a byte that was only on its way":       {func(h *queue.Half) int64 { return (h.Size + h.Reach) / 2 / (sealBlock + 16) * sealBlock }, false, whySecretly},
		"a byte that nobody has read yet":       {func(*queue.Half) int64 { return size - 1 }, false, ""},
		"nobody knows how far the last one was": {func(*queue.Half) int64 { return -1 }, true, whyUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			disk, files := localDisk(t), New(runtime)
			to, _, h := hookedSFTP(t, false)
			disk.write("film", content)
			var written atomic.Int64
			h.set(func() {
				h.write = func(_ string, _ int64, data []byte) error {
					if written.Add(int64(len(data))) > size/2 {
						return errors.New("no space left on device")
					}
					return nil
				}
			})
			k := newPersistent(t, files, disk.at("film"), to.at("film"))
			k.seals = 3
			var early queue.Half // much more was on its way when the server has said for the last time what it has
			k.say = func(p queue.Progress) {
				if k.progress(p); early.Size < size/4 && p.Half != nil {
					early = *p.Half
				}
			}
			if _, err := k.try(); err == nil || k.half == nil || !k.half.GoesOn || early.Size == 0 || k.half.Reach <= early.Size+4*sealBlock {
				t.Fatalf("%v, and it has left %+v", err, k.half)
			}
			k.say, k.half.Size, k.half.Sum = k.progress, early.Size, early.Sum
			h.set(func() { h.write = nil })
			now := content
			if at := test.change(k.half); at >= 0 {
				changeInSecret(t, disk, "film", at)
				now, _ = disk.read("film")
			}
			if test.crash {
				k.half.Reach, k.half.ReachSum = 0, nil
			}
			k.finish(3)
			stored, _ := to.read("film")
			if got, ok := k.seals.opened(stored); !ok || got != now {
				t.Errorf("the copy has %d bytes, and opens: %t", len(got), ok)
			}
			if want := []string{test.why}; test.why != "" && !slices.Equal(k.why, want) || test.why == "" && len(k.why) > 0 {
				t.Errorf("it began anew %q, want %q", k.why, test.why)
			}
		})
	}
}

// The source is read once to see that it is the same, and once more to send it. If it changes in between, nothing of what is different gets out.
func TestHalfChangesWhileItIsEncryptedAgain(t *testing.T) {
	const size, reach, changed = 5<<20 + 1000, 3<<20 + 500, 2<<20 + 77
	content := bytesOf(size)
	random := []byte(text(24))
	stored := string(password(3).seal([]byte(content), random))
	turned := turn(0, 3)
	seen, sum := []byte(content), sha256.Sum256([]byte(stored[:reach]))
	r := &resumed{last: &queue.Half{Size: 1 << 20, Reach: reach, ReachSum: sum[:], Head: []byte(stored[:sealHead])}}
	if err := r.sealAgain(t.Context(), turned, object.NewMemoryObject("film", time.Now(), seen)); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r.seal(strings.NewReader(content))); err != nil || string(got) != stored {
		t.Errorf("the same file became %d bytes, %v", len(got), err)
	}
	seen[changed] ^= 1
	got, err := io.ReadAll(r.seal(bytes.NewReader(seen)))
	if !errors.Is(err, queue.BeginsAnew{Why: whySecretly}) || len(got) > changed || !strings.HasPrefix(stored, string(got)) {
		t.Errorf("%d bytes got out, %v", len(got), err)
	}
	seen[changed] ^= 1
	if _, err := io.ReadAll(r.seal(bytes.NewReader(seen[:changed]))); !errors.Is(err, queue.BeginsAnew{Why: whySecretly}) {
		t.Errorf("a file that has become shorter: %v", err)
	}
	for _, lost := range []error{fmt.Errorf("connection lost: %w", io.EOF), io.ErrUnexpectedEOF} { // as they say it over SFTP and over HTTP
		broken := io.MultiReader(bytes.NewReader(seen[:changed]), iotest.ErrReader(lost))
		if _, err := io.ReadAll(r.seal(broken)); !errors.Is(err, lost) || errors.As(err, new(queue.BeginsAnew)) {
			t.Errorf("a line that has broken: %v", err)
		}
		again := &resumed{last: r.last}
		film := brokenFile{object.NewMemoryObject("film", time.Now(), seen), lost}
		if err := again.sealAgain(t.Context(), turned, film); !errors.Is(err, lost) || errors.As(err, new(queue.BeginsAnew)) {
			t.Errorf("a line that has broken in the first look: %v", err)
		}
	}
	seen[size-1] ^= 1 // behind what was ever encrypted
	if got, err := io.ReadAll(r.seal(bytes.NewReader(seen))); err != nil || len(got) != len(stored) {
		t.Errorf("a change at the end: %d bytes, %v", len(got), err)
	}
}

// When the engine stops, an upload says what it has left before the database is closed. Without that, a copy into an encrypted folder would begin anew after
// every restart.
func TestLastWordBeforeTheEnd(t *testing.T) {
	const size = 6 << 20
	disk, to := localDisk(t), openSSH(t, nil)
	disk.write("film", bytesOf(size))
	for range 5 {
		k := newPersistent(t, New(runtime), disk.at("film"), to.at("film"))
		ctx, stop := context.WithCancelCause(t.Context())
		u := k.u
		u.Half, u.Turn = &queue.Half{}, turn(0, 3)
		var hasEnded atomic.Bool
		var reach atomic.Int64
		_, err := k.files.Upload(ctx, u, func(p queue.Progress) {
			if p.Bytes > size/2 {
				stop(queue.ErrStops)
			}
			if p.Half != nil && !hasEnded.Load() {
				reach.Store(p.Half.Reach)
			}
		})
		hasEnded.Store(true)
		stop(nil)
		if err == nil || reach.Load() == 0 {
			t.Errorf("%v, and it was encrypted as far as %d", err, reach.Load())
		}
		eventually(t, "the call goes on", func() bool { return !k.files.isBusy(u.Item) })
		retry(t, func() error { return k.files.Discard(t.Context(), u) })
	}
}

// A half and the rest of another file never come together, however little is different. The source is at a server here, where nobody can read all of it
// again for nothing.
func TestHalfOfAnotherFile(t *testing.T) {
	const size = 12 << 20
	content := []byte(bytesOf(size))
	other := []byte(bytesOf(size + 1))[:size]
	for name, test := range map[string]struct {
		change func(now []byte, half int64)
		isSeen bool // it has another time
		why    string
	}{
		"one byte":                   {func(now []byte, _ int64) { now[200_000] ^= 1 }, true, whyChanged},
		"all but the end":            {func(now []byte, half int64) { copy(now[:half-overlap], other) }, false, whySecretly},
		"only the end of the half":   {func(now []byte, half int64) { now[half-10] ^= 1 }, false, whySecretly},
		"only what is still to come": {func(now []byte, _ int64) { now[size-10] ^= 1 }, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			g, disk, files := webDAV(t, nil), localDisk(t), New(runtime)
			g.write("film", string(content))
			k := newPersistent(t, files, g.at("film"), disk.at("film"))
			var stop context.CancelFunc
			k.ctx, stop = context.WithCancel(t.Context())
			k.say = func(p queue.Progress) {
				k.progress(p)
				if p.Bytes > size/2 {
					stop()
				}
			}
			if _, err := k.try(); err == nil || k.half == nil || k.half.Size < 2*overlap || k.half.Size > size-100 {
				t.Fatalf("%v, and it has left %+v", err, k.half)
			}
			stop()
			path := filepath.Join(g.root, "film")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			now, at := bytes.Clone(content), info.ModTime()
			test.change(now, k.half.Size)
			if g.write("film", string(now)); test.isSeen {
				at = at.Add(5 * time.Second)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			k.ctx, k.say = t.Context(), k.progress
			k.finish(3)
			disk.wantFile(t, "film", string(now))
			if want := []string{test.why}; test.why != "" && !slices.Equal(k.why, want) || test.why == "" && len(k.why) > 0 {
				t.Errorf("it began anew %q, want %q", k.why, test.why)
			}
		})
	}
}

// An SMB server says when anything of a file was changed, and programs that put the time of a file back leave that alone. So there such a change is seen for
// certain, also one byte in the middle, which the samples find only by chance.
func TestChangeInSecretIsSeenOverSMB(t *testing.T) {
	const size = 12 << 20
	g, disk, files := smbShare(t, "data", nil), localDisk(t), New(runtime)
	g.write("film", bytesOf(size))
	k := newPersistent(t, files, g.at("film"), disk.at("film"))
	var stop context.CancelFunc
	k.ctx, stop = context.WithCancel(t.Context())
	k.say = func(p queue.Progress) {
		if k.progress(p); p.Bytes > size/2 {
			stop()
		}
	}
	if _, err := k.try(); err == nil || k.half == nil || k.half.Size < 3*overlap {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	stop()
	changeInSecret(t, g, "film", 2_000_000)
	now, _ := g.read("film")
	k.ctx, k.say = t.Context(), k.progress
	k.finish(3)
	disk.wantFile(t, "film", now)
	if !slices.Equal(k.why, []string{whyChanged}) {
		t.Errorf("it began anew %q", k.why)
	}
}

// A server that has started again can have lost the end of a half and show its size all the same. That is found before the rest is sent, and not after.
func TestHalfThatTheServerHasLost(t *testing.T) {
	const size = 12 << 20
	disk, to, files := localDisk(t), openSSH(t, nil), New(runtime)
	disk.write("film", bytesOf(size))
	l := theLine(t, to)
	k := newPersistent(t, files, disk.at("film"), to.at("film"))
	l.breakAfter(size / 2)
	if _, err := k.try(); err == nil || k.half == nil || !k.half.GoesOn {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	l.breakAfter(0)
	name := filepath.Join(to.root, partial(k.u))
	if err := errors.Join(os.Truncate(name, k.half.Size-100_000), os.Truncate(name, k.half.Size)); err != nil {
		t.Fatal(err)
	}
	up := l.up.Load()
	if _, err := k.try(); err == nil || !slices.Equal(k.why, []string{whyGone}) || l.up.Load()-up > size/4 {
		t.Errorf("%v, it began anew %q, after %d bytes", err, k.why, l.up.Load()-up)
	}
}

// Before anything is encrypted with an old number, nobody knows any more how far that was used. So if the engine ends in the middle of it, the next one
// does not believe what was so before.
func TestWordIsTakenBack(t *testing.T) {
	const size = 6 << 20
	disk, files := localDisk(t), New(runtime)
	to, _, h := hookedSFTP(t, false)
	disk.write("film", bytesOf(size))
	k := newPersistent(t, files, disk.at("film"), to.at("film"))
	k.seals = 3
	upTo := func(most int64) {
		h.set(func() {
			h.write = func(_ string, at int64, data []byte) error {
				if at+int64(len(data)) > most {
					return errors.New("no space left on device")
				}
				return nil
			}
		})
	}
	upTo(size / 3)
	if _, err := k.try(); err == nil || k.half == nil || k.half.Reach == 0 {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	upTo(2 * size / 3)
	hasEnded := false
	k.say = func(p queue.Progress) {
		if !hasEnded {
			k.progress(p)
		}
		hasEnded = hasEnded || p.Half != nil // the first word comes before anything is sent, and then the engine is dead
	}
	if _, err := k.try(); err == nil || k.half.Reach != 0 {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	h.set(func() { h.write = nil })
	k.say = k.progress
	k.finish(3)
	if !slices.Equal(k.why, []string{whyUnknown}) {
		t.Errorf("it began anew %q", k.why)
	}
}

// blocksSeen has what somebody at the target sees of an encrypted file: the hash of each block by its random number and its place.
type blocksSeen struct {
	mu    sync.Mutex
	seen  map[string][32]byte
	twice int // how many had two contents
}

// add takes a piece of the file whose first bytes are head.
func (b *blocksSeen) add(head string, at int, piece string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = map[string][32]byte{}
	}
	const stored = sealBlock + 16
	for i := max(0, at-sealHead+stored-1) / stored; sealHead+(i+1)*stored <= at+len(piece); i++ {
		key, sum := fmt.Sprintf("%x %d", head, i), sha256.Sum256([]byte(piece[sealHead+i*stored-at:][:stored]))
		if last, isKnown := b.seen[key]; isKnown && last != sum {
			b.twice++
		}
		b.seen[key] = sum
	}
}

// Somebody puts the state of filebridge back to what it was yesterday, or a virtual machine goes back. Then it knows an old half, and not that it has gone
// on with it since. If the source was changed in secret meanwhile, two contents would get one random number.
func TestHalfFromAnEarlierState(t *testing.T) {
	for name, start := range map[string]func(t *testing.T) (to *target, size int, stops [2]int64, upTo func(part int64)){
		"parts of a store": func(t *testing.T) (*target, int, [2]int64, func(int64)) {
			g, server := partsOfStore(t)
			var fails atomic.Int64
			failingPart(server, &fails)
			// When part 2 fails, rclone can already have read part 3. The store must have part 4 on the next try.
			return g, 23 << 20, [2]int64{2, 5}, fails.Store
		},
		"a server": func(t *testing.T) (*target, int, [2]int64, func(int64)) {
			g, _, h := hookedSFTP(t, false)
			return g, 5 << 20, [2]int64{2, 4}, func(part int64) {
				h.set(func() {
					h.write = func(_ string, at int64, data []byte) error {
						if part > 0 && at+int64(len(data)) > part<<20 {
							return errors.New("no space left on device")
						}
						return nil
					}
				})
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			disk := localDisk(t)
			to, size, stops, upTo := start(t)
			disk.write("film", bytesOf(size))
			k := newPersistent(t, New(runtime), disk.at("film"), to.at("film"))
			k.seals = 3
			var last queue.Half
			for _, part := range stops {
				upTo(part)
				last = *cmp.Or(k.half, &queue.Half{})
				if _, err := k.try(); err == nil || k.half == nil || !k.half.GoesOn || k.half.Reach <= last.Reach {
					t.Fatalf("%v, and it has left %+v", err, k.half)
				}
			}
			if k.half.Size <= last.Reach {
				t.Fatalf("the target has %d bytes, want more than the %d read on the first try", k.half.Size, last.Reach)
			}
			changeInSecret(t, disk, "film", last.Reach+sealBlock)
			now, _ := disk.read("film")
			k.half = &last
			upTo(0)
			k.finish(2)
			if !slices.Equal(k.why, []string{whyGone}) {
				t.Errorf("it began anew %q", k.why)
			}
			stored, found := to.read("film")
			if !found || stored == "" {
				t.Fatal("the copy is missing or empty")
			}
			if got, ok := k.seals.opened(stored); !ok || got != now {
				t.Errorf("the copy has %d bytes, and opens: %t", len(got), ok)
			}
			if server, ok := storesOfParts.Load(to.id); ok {
				if left := server.(*s3test.Server).Unfinished(); len(left) > 0 {
					t.Errorf("the store still has the uploads %q", left)
				}
			}
		})
	}
}

// Some stores say only at the end that they know no condition for the name. Then all of the file goes there once more in the same call, and the source can
// have changed since.
func TestSecondCopyHasANumberOfItsOwn(t *testing.T) {
	const size = 23 << 20
	g, server := partsOfStore(t)
	disk := localDisk(t)
	disk.write("film", bytesOf(size))
	server.Set(func(o *s3test.Switches) { o.RefusesNewInParts = true })
	var fails atomic.Int64
	fails.Store(4)
	var seen blocksSeen
	var mu sync.Mutex
	head, hasChanged := "", false
	server.FailAtOnce(func(r s3test.Request) s3test.Fault {
		part, _ := strconv.Atoi(r.HTTP.URL.Query().Get("partNumber"))
		if int64(part) == fails.Load() && part > 0 {
			return s3test.Denied
		}
		if part > 0 {
			body, _ := io.ReadAll(r.HTTP.Body)
			r.HTTP.Body = io.NopCloser(bytes.NewReader(body))
			mu.Lock()
			if part == 1 {
				head = string(body[:sealHead])
			}
			seen.add(head, (part-1)*5<<20, string(body))
			mu.Unlock()
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Operation == "CompleteMultipartUpload" && !hasChanged {
			hasChanged = true
			changeInSecret(t, disk, "film", size-1000)
		}
		return s3test.None
	})
	k := newPersistent(t, New(runtime), disk.at("film"), g.at("film"))
	k.seals = 3
	if _, err := k.try(); err == nil || k.half.Reach == 0 {
		t.Fatalf("%v, and it has left %+v", err, k.half)
	}
	fails.Store(0)
	k.finish(1)
	now, _ := disk.read("film")
	stored, _ := g.read("film")
	if got, ok := k.seals.opened(stored); !ok || got != now || !hasChanged || k.resumed != 1 {
		t.Errorf("the copy has %d bytes, and opens: %t; %d tries went on", len(got), ok, k.resumed)
	}
	if seen.twice > 0 || len(seen.seen) == 0 {
		t.Errorf("%d of %d blocks had two contents", seen.twice, len(seen.seen))
	}
	if marked := server.Versions()["film"][0].Header.Get("X-Amz-Meta-" + headMarker); marked != "" && marked != fmt.Sprintf("%x", stored[:sealHead]) {
		t.Errorf("the store says that the file begins with %s", marked)
	}
	if left := server.Unfinished(); len(left) != 0 {
		t.Errorf("the store still has the uploads %q", left)
	}
}
