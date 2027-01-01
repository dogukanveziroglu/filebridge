package transfer

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/nacl/secretbox"
)

// password is a key of the tests. What it seals has the form that lens gives a file: a head with a random number, and blocks with a tag each.
type password byte

const (
	sealHead  = 32
	sealBlock = 64 << 10
	sealMagic = "SEALED\x00\x00"
)

func (p password) size(plain int64) int64 {
	return sealHead + plain + (plain+sealBlock-1)/sealBlock*secretbox.Overhead
}

func (p password) seal(plain, random []byte) []byte {
	key := [32]byte{byte(p)}
	out := append([]byte(sealMagic), random...)
	for i := 0; len(plain) > 0; i++ {
		n := min(len(plain), sealBlock)
		out = secretbox.Seal(out, plain[:n], blockNumber(random, i), &key)
		plain = plain[n:]
	}
	return out
}

func blockNumber(random []byte, i int) *[24]byte {
	number := [24]byte(random)
	binary.LittleEndian.PutUint32(number[:], binary.LittleEndian.Uint32(number[:])+uint32(i))
	return &number
}

// opened is the opposite of seal.
func (p password) opened(stored string) (plain string, ok bool) {
	in, err := p.open(strings.NewReader(stored))
	if err != nil {
		return "", false
	}
	all, err := io.ReadAll(in)
	return string(all), err == nil
}

var errBlock = wire.Errorf(wire.CodeRemoteError, "a block does not open")

func (p password) open(stored io.Reader) (io.Reader, error) {
	head := make([]byte, sealHead)
	if _, err := io.ReadFull(stored, head); err != nil || string(head[:8]) != sealMagic {
		return nil, errBlock
	}
	return &unsealing{in: stored, key: [32]byte{byte(p)}, random: head[8:]}, nil
}

type unsealing struct {
	in     io.Reader
	key    [32]byte
	random []byte
	i      int
	left   []byte
}

func (o *unsealing) Read(b []byte) (int, error) {
	if len(o.left) == 0 {
		block := make([]byte, sealBlock+secretbox.Overhead)
		n, err := io.ReadFull(o.in, block)
		if n == 0 {
			return 0, err
		}
		var ok bool
		if o.left, ok = secretbox.Open(nil, block[:n], blockNumber(o.random, o.i), &o.key); !ok {
			return 0, errBlock
		}
		o.i++
	}
	n := copy(b, o.left)
	o.left = o.left[n:]
	return n, nil
}

// sealing seals block by block, as the bytes come.
type sealing struct {
	in     io.Reader
	key    [32]byte
	random []byte
	i      int
	left   []byte
}

func (s *sealing) Read(b []byte) (int, error) {
	if len(s.left) == 0 {
		block := make([]byte, sealBlock)
		n, err := io.ReadFull(s.in, block)
		if n == 0 {
			return 0, err
		}
		s.left = secretbox.Seal(nil, block[:n], blockNumber(s.random, s.i), &s.key)
		s.i++
	}
	n := copy(b, s.left)
	s.left = s.left[n:]
	return n, nil
}

// turn is what the layer gives to an upload. from and to are 0 for a file that is not encrypted.
func turn(from, to password) *queue.Turn {
	turned := &queue.Turn{Size: func(stored int64) (int64, error) {
		if from != 0 {
			if stored -= sealHead; stored < 0 {
				return 0, wire.Errorf(wire.CodeRemoteError, "no file has this size")
			}
			stored -= (stored + sealBlock + secretbox.Overhead - 1) / (sealBlock + secretbox.Overhead) * secretbox.Overhead
		}
		if to != 0 {
			stored = to.size(stored)
		}
		return stored, nil
	}}
	if from != 0 {
		turned.Open, turned.OpenHead = from.open, sealHead
		turned.Within = func(begin []byte, at int64) (int64, func(io.Reader) (io.Reader, error), error) {
			first := at / sealBlock
			return sealHead + first*(sealBlock+secretbox.Overhead), func(stored io.Reader) (io.Reader, error) {
				in := &unsealing{in: stored, key: [32]byte{byte(from)}, random: begin[8:sealHead], i: int(first)}
				_, err := io.CopyN(io.Discard, in, at%sealBlock)
				return in, err
			}, nil
		}
	}
	if to != 0 {
		turned.Head = sealHead
		turned.NewSeal = func(begin []byte) (func(io.Reader) io.Reader, error) {
			random := make([]byte, 24)
			if _, err := rand.Read(random); err != nil {
				return nil, err
			}
			if begin != nil {
				if len(begin) < sealHead || string(begin[:8]) != sealMagic {
					return nil, queue.ErrExists
				}
				random = begin[8:sealHead]
			}
			return func(plain io.Reader) io.Reader {
				return io.MultiReader(bytes.NewReader(append([]byte(sealMagic), random...)), &sealing{in: plain, key: [32]byte{byte(to)}, random: random})
			}, nil
		}
	}
	return turned
}

func sumOf(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }

// Files go into an encrypted folder, from one to another, and out again, on every kind of target.
func TestTurnedUploads(t *testing.T) {
	t.Parallel()
	files, disk := New(runtime), localDisk(t)
	sftp, _ := sftpServer(t, testssh.Config{})
	s3, _ := objectStore(t, nil)
	for name, test := range map[string]struct {
		*target
		verified string
	}{"disk": {localDisk(t), "readback"}, "sftp": {sftp, "readback"}, "webdav": {webDAV(t, nil), "readback"}, "s3": {s3, "hash:md5"}, "memory": {memory(t), "readback"}} {
		t.Run(name, func(t *testing.T) {
			to := test.target
			for _, size := range []int{0, 1, sealBlock - 1, sealBlock, sealBlock + 1, 3*sealBlock + 5} {
				plain := text(size)
				in, across, out := fmt.Sprintf("in-%d", size), fmt.Sprintf("across-%d", size), fmt.Sprintf("out-%d", size)
				disk.write(in, plain)
				steps := []struct {
					from, to     wire.Location
					opens, seals password
				}{
					{disk.at(in), to.at(in), 0, 1}, {to.at(in), to.at(across), 1, 2}, {to.at(across), to.at(out), 2, 0},
				}
				for _, step := range steps {
					u := newUpload(t, files, step.from, step.to)
					u.Turn = turn(step.opens, step.seals)
					most := int64(0)
					r, err := files.Upload(t.Context(), u, func(p queue.Progress) { most = max(most, p.Bytes) })
					if err != nil {
						t.Fatalf("%d bytes to %s: %v", size, step.to.Path, err)
					}
					if err := files.Commit(t.Context(), u, r); err != nil {
						t.Fatalf("%d bytes to %s: Commit: %v", size, step.to.Path, err)
					}
					stored, _ := to.read(step.to.Path)
					got, ok := stored, true
					want := queue.Receipt{Verified: test.verified, Committed: r.Committed, Size: int64(size), SHA256: sumOf(stored), Shown: r.Shown}
					if step.seals != 0 {
						got, ok = step.seals.opened(stored)
						want.Size, want.Plain = step.seals.size(int64(size)), sumOf(plain)
					}
					if !ok || got != plain {
						t.Errorf("%d bytes to %s: %d other ones are there", size, step.to.Path, len(got))
					}
					if r != want || r.Shown == nil || *r.Shown.Size != want.Size || r.Content() != sumOf(plain) || most != want.Size {
						t.Errorf("%d bytes to %s: got %+v, want %+v, and %d bytes at the end", size, step.to.Path, r, want, most)
					}
				}
			}
		})
	}
}

// Some servers do not say how large a file is, and make it anew each time that somebody reads it.
func TestTurnedSourcesWithoutASize(t *testing.T) {
	t.Parallel()
	contents := map[string]string{"/file": text(300_000), "/empty": ""}
	for name, plain := range contents {
		contents["/sealed "+name[1:]] = string(password(1).seal([]byte(plain), make([]byte, 24)))
	}
	stream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<a href="file">file</a><a href="empty">empty</a><a href="sealed%20file">sealed file</a><a href="sealed%20empty">sealed empty</a>`)
			return
		}
		if w.(http.Flusher).Flush(); r.Method != http.MethodHead { // no length
			_, _ = io.WriteString(w, contents[r.URL.Path])
		}
	}))
	t.Cleanup(stream.Close)
	files, web := New(runtime), connect(t, "http", "", map[string]string{"url": stream.URL})
	s3, _ := objectStore(t, nil)
	for name, to := range map[string]*target{"disk": localDisk(t), "s3": s3, "memory": memory(t)} {
		for _, source := range []string{"file", "empty"} {
			for _, step := range []struct {
				from         string
				opens, seals password
			}{{source, 0, 1}, {"sealed " + source, 1, 2}, {"sealed " + source, 1, 0}} {
				target := fmt.Sprintf("%s-%d-%d", source, step.opens, step.seals)
				u := queue.Upload{Item: fmt.Sprintf("i%d", number.Add(1)), Source: wire.Location{Connection: web, Path: step.from}, Target: to.at(target), Turn: turn(step.opens, step.seals)}
				r, err := files.Upload(t.Context(), u, ignore)
				if err == nil {
					err = files.Commit(t.Context(), u, r)
				}
				if err != nil {
					t.Fatalf("%s to %s: %v", target, name, err)
				}
				stored, _ := to.read(target)
				got, ok := stored, true
				if step.seals != 0 {
					got, ok = step.seals.opened(stored)
				}
				if plain := contents["/"+source]; !ok || got != plain || r.Content() != sumOf(plain) || r.Size != int64(len(stored)) {
					t.Errorf("%s to %s: got %d bytes, %+v", target, name, len(got), r)
				}
			}
		}
	}
}

// witness writes down everything that a server gets.
type witness struct {
	mu   sync.Mutex
	seen bytes.Buffer
}

func (w *witness) before(next http.Handler) http.Handler {
	return http.HandlerFunc(func(answer http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		w.mu.Lock()
		fmt.Fprintf(&w.seen, "%s %s\n", r.Method, r.URL)
		_ = r.Header.Write(&w.seen)
		w.seen.Write(body)
		w.mu.Unlock()
		next.ServeHTTP(answer, r)
	})
}

// finds returns what the server has seen of a file.
func (w *witness) finds(name, content string) (found []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := w.seen.String()
	w.seen.Reset()
	words := map[string]string{"the name": name, "the type": "image/jpeg", "the start": content[:30], "the end": content[len(content)-30:]}
	m, s, l := md5.Sum([]byte(content)), sha1.Sum([]byte(content)), sha256.Sum256([]byte(content))
	for kind, sum := range map[string][]byte{"MD5": m[:], "SHA1": s[:], "SHA256": l[:]} {
		words[kind], words[kind+" in capital letters"], words[kind+" in base64"] = hex.EncodeToString(sum), strings.ToUpper(hex.EncodeToString(sum)), base64.StdEncoding.EncodeToString(sum)
	}
	for what, word := range words {
		if strings.Contains(seen, word) {
			found = append(found, what)
		}
	}
	return found
}

// Whatever a server asks for or is told by itself, it hears nothing about the plain file: no name, no hash, no type and no byte of it.
func TestNothingPlainReachesAServer(t *testing.T) {
	t.Parallel()
	files, disk := New(runtime), localDisk(t)
	content := text(150_000)
	disk.write("holiday.jpg", content)

	see := &witness{}
	behind := func(next http.Handler) string {
		server := httptest.NewServer(see.before(next))
		t.Cleanup(server.Close)
		return server.URL
	}
	ownCloud := webDAV(t, nil)
	c, err := connections.Connection(ownCloud.id)
	if err != nil {
		t.Fatal(err)
	}
	ownCloud.id = connect(t, "webdav", "", map[string]string{"url": behind(proxyTo(t, c.Options["url"])), "vendor": "owncloud"})
	store := s3test.Start(t)
	options := store.Options()
	options["endpoint"] = behind(store)
	// It has nothing, and says yes to everything. The copy fails at the end, but then it has seen all of it.
	azure := connect(t, "azureblob", "container", map[string]string{"account": "someone", "key": base64.StdEncoding.EncodeToString([]byte("no secret")), "endpoint": behind(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Header().Set("X-Ms-Error-Code", "BlobNotFound")
		w.WriteHeader(http.StatusNotFound)
	}))})
	for name, id := range map[string]string{"ownCloud": ownCloud.id, "S3": connect(t, "s3", s3test.Bucket, options), "Azure": azure} {
		upload := func(target string, turned *queue.Turn) []string {
			u := newUpload(t, files, disk.at("holiday.jpg"), wire.Location{Connection: id, Path: target})
			u.Turn = turned
			if _, err := files.Upload(t.Context(), u, ignore); err != nil && id != azure {
				t.Errorf("%s: %v", name, err)
			}
			return see.finds("holiday", content)
		}
		if found := upload("plain-holiday.jpg", nil); len(found) < 4 {
			t.Errorf("%s: this finds only %q of a plain file, so it proves nothing", name, found)
		}
		if found := upload("sealed", turn(0, 1)); len(found) > 0 {
			t.Errorf("%s has seen %q", name, found)
		}
		if found := upload("readable.jpg", turn(0, 1)); len(found) > 0 { // with a setting for names that adds nothing
			t.Errorf("%s has seen %q of a file with a readable name", name, found)
		}
		if _, err := files.NewFile(t.Context(), wire.Location{Connection: id, Path: "empty.jpg"}, password(1).seal(nil, make([]byte, 24))); err != nil && id != azure {
			t.Errorf("%s: a new file: %v", name, err)
		}
		if found := see.finds("holiday", content); len(found) > 0 {
			t.Errorf("%s has seen %q of a new file", name, found)
		}
	}
	// What comes out is a file like every other one, with the type that its name says.
	store.Put("sealed-photo", string(password(1).seal([]byte(content), make([]byte, 24))))
	s3 := &target{id: connect(t, "s3", s3test.Bucket, store.Options())}
	u := newUpload(t, files, s3.at("sealed-photo"), s3.at("photo.jpg"))
	u.Turn = turn(1, 0)
	if _, err := files.Upload(t.Context(), u, ignore); err != nil {
		t.Error(err)
	}
	if photo := store.Versions()["photo.jpg"]; len(photo) != 1 || photo[0].Content != content || photo[0].Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("got %d versions", len(photo))
	}
}

// Some backends read a file twice, or only a part of it, to find out something about it before the upload.
func TestSealedSource(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	plain := text(100_000)
	disk.write("a.jpg", plain)
	err := runtime.Use(t.Context(), []string{disk.id, disk.id}, func(ctx context.Context, b []*rcl.Backend) error {
		o, _, err := b[0].Find(ctx, "a.jpg")
		if err != nil {
			return err
		}
		for name, turned := range map[string]*queue.Turn{"into a folder": turn(0, 1), "between two": turn(0, 2)} {
			src := newSource(ctx, o, b[1], "i1")
			if err := src.turned(turned, "x"); err != nil {
				return err
			}
			read := func() string {
				in, err := src.Open(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer in.Close()
				all, err := io.ReadAll(in)
				if err != nil || int64(len(all)) != src.Size() {
					t.Errorf("%s: read %d bytes of %d, %v", name, len(all), src.Size(), err)
				}
				return string(all)
			}
			first, second := read(), read()
			src.again()
			if other := read(); first != second || other == first {
				t.Errorf("%s: two readings of one attempt are alike: %v; those of two attempts: %v", name, first == second, other == first)
			}
			for _, option := range []fs.OpenOption{&fs.RangeOption{Start: 0, End: 10}, &fs.SeekOption{Offset: 5}} {
				if in, err := src.Open(ctx, option); err == nil {
					part, _ := io.ReadAll(in)
					t.Errorf("%s: %s gives %q", name, option, part)
				}
			}
			for _, kind := range b[0].Hashes().Array() {
				if sum, err := src.Hash(ctx, kind); sum != "" || err != nil {
					t.Errorf("%s: its %s is %s, %v", name, kind, sum, err)
				}
			}
			if kind := fs.MimeType(ctx, fs.NewOverrideRemote(src, "y")); kind != unknownKind {
				t.Errorf("%s: its type is %s", name, kind)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// The answer to an upload into an object store is lost. Two encryptions of one file are never alike, and still the next call sees that the
// file is there already.
func TestSealedUploadIsTakenUp(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	content := text(100_000)
	disk.write("a", content)
	disk.write("other", text(100_000))
	store, server := objectStore(t, nil)
	for name, to := range map[string]*target{"s3": store, "memory": memory(t)} {
		files := New(runtime)
		u := newUpload(t, files, disk.at("a"), to.at("a"))
		u.Turn = turn(0, 1)
		first, err := files.Upload(t.Context(), u, ignore)
		if err != nil {
			t.Fatal(err)
		}
		stored, _ := to.read("a")
		server.Requests() // which forgets them
		next := u
		next.Item += "x"
		for _, u := range []queue.Upload{u, next} {
			if again, err := New(runtime).Upload(t.Context(), u, ignore); err != nil || !reflect.DeepEqual(again, first) {
				t.Errorf("%s: got %+v, %v; want %+v", name, again, err, first)
			}
		}
		u = newUpload(t, files, disk.at("other"), to.at("a"))
		u.Turn = turn(0, 1)
		_, err = files.Upload(t.Context(), u, ignore)
		wantExists(t, err)
		next.Turn = turn(0, 2) // another password
		_, err = files.Upload(t.Context(), next, ignore)
		wantExists(t, err)
		to.wantFile(t, "a", stored)
		// A file of the same size that is not encrypted.
		same := text(len(stored))
		to.write("b", same)
		u = newUpload(t, files, disk.at("a"), to.at("b"))
		u.Turn = turn(0, 1)
		_, err = files.Upload(t.Context(), u, ignore)
		wantExists(t, err)
		to.wantFile(t, "b", same)
		if name == "s3" {
			if sent := server.Requests()["PutObject"]; sent != 0 {
				t.Errorf("%d more objects were sent", sent)
			}
		}
	}
}

// The answer to an upload into an object store is lost, and the store does it at any moment of the calls that follow, also after a new start of
// the engine, and in the place of the second one if it does not look at conditions. Whichever of the two is there, it is the copy, and nobody
// hears that it is damaged, or uploads it once more.
func TestSealedUploadThatArrivesLate(t *testing.T) {
	t.Parallel()
	source := localDisk(t)
	source.write("a", theNew)
	for _, isLoose := range []bool{false, true} {
		for _, isAgain := range []bool{false, true} {
			for after := 1; ; after++ {
				to, server := objectStore(t, nil)
				server.Set(func(w *s3test.Switches) { w.Versions, w.IgnoresNew = s3test.Enabled, isLoose })
				files := New(runtime)
				u := newUpload(t, files, source.at("a"), to.at("a"))
				u.Turn = turn(0, 1)
				var sentAt atomic.Int64 // several requests can come at once
				var hasHappened atomic.Bool
				server.Fail(func(r s3test.Request) s3test.Fault {
					switch {
					case r.Operation == "PutObject" && sentAt.CompareAndSwap(0, int64(r.Number)):
						return s3test.Late
					case sentAt.Load() > 0 && r.Number >= int(sentAt.Load())+after && hasHappened.CompareAndSwap(false, true):
						server.Deliver()
					}
					return s3test.None
				})
				r, err := queue.Receipt{}, errors.New("nobody has asked")
				var said []error
				for try := 0; err != nil && try < 5; try++ {
					u.Item = fmt.Sprintf("i%d", number.Add(1)) // as in the queue, so the marker is another one each time
					if r, err = files.Upload(t.Context(), u, ignore); errors.Is(err, errDiffers) {
						t.Errorf("it is said to be damaged: %v", err)
					}
					if said = append(said, err); isAgain {
						files = New(runtime)
					}
				}
				stored := server.Objects()["a"]
				if plain, ok := password(1).opened(stored); err != nil || !ok || plain != theNew || r.SHA256 != sumOf(stored) || r.Plain != sumOf(theNew) {
					t.Errorf("%+v, %q, and there is %q, %t", r, said, plain, ok)
				}
				if sent := server.Requests()["PutObject"]; sent > 2 || t.Failed() {
					t.Fatalf("without conditions %t, a new start %t, before request %d after it: %d objects were sent, %q", isLoose, isAgain, after, sent, said)
				}
				if !hasHappened.Load() {
					break
				}
			}
		}
	}
}

// As above, and the source goes away at any moment of the second try, or cannot be read just then. The good copy can be the last one, so it stays,
// and nobody hears that it is damaged.
func TestSealedUploadThatArrivesLateWithoutItsSource(t *testing.T) {
	t.Parallel()
	for _, isBack := range []bool{false, true} {
		for before := 1; before <= 8; before++ {
			source := localDisk(t)
			source.write("a", theNew)
			to, server := objectStore(t, nil)
			server.Set(func(w *s3test.Switches) { w.IgnoresNew = true })
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			u.Turn = turn(0, 1)
			file := filepath.Join(source.root, "a")
			var mu sync.Mutex // a request can come while the one before is still at work
			first, second, isAway := 0, 0, false
			server.Fail(func(r s3test.Request) s3test.Fault {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case first == 0 && r.Operation == "PutObject":
					first = r.Number
					return s3test.Late
				case first > 0 && second == 0 && r.Operation == "PutObject":
					second = r.Number
				case second > 0 && r.Number == second+2: // the second one is there, after its last look at the name
					server.Deliver()
				}
				if second > 0 && !isAway && r.Number >= second+before {
					isAway = true
					if err := os.Rename(file, file+" away"); err != nil {
						t.Error(err)
					}
				}
				return s3test.None
			})
			err := errors.New("nobody has asked")
			for try := 0; err != nil && try < 4; try++ {
				u.Item = fmt.Sprintf("i%d", number.Add(1))
				if _, err = files.Upload(t.Context(), u, ignore); errors.Is(err, errDiffers) {
					t.Errorf("before request %d: it is said to be damaged: %v", before, err)
				}
				if err != nil {
					_ = files.Discard(t.Context(), u)
				}
				mu.Lock()
				if isAway && isBack {
					_ = os.Rename(file+" away", file)
				}
				mu.Unlock()
			}
			if plain, ok := password(1).opened(server.Objects()["a"]); !ok || plain != theNew || isBack && err != nil {
				t.Errorf("before request %d, the source is back %t: %v, and there is %q", before, isBack, err, plain)
			}
			if sent := server.Requests()["PutObject"]; sent != 2 {
				t.Errorf("before request %d, the source is back %t: %d objects were sent", before, isBack, sent)
			}
		}
	}
}

// Nobody can read what a bucket keeps in an archive. The random number of a file there is in its metadata too.
func TestSealedUploadIsTakenUpInAnArchive(t *testing.T) {
	t.Parallel()
	disk := localDisk(t)
	disk.write("a", text(100_000))
	disk.write("other", text(100_000))
	disk.write("empty", "")
	to, server := objectStore(t, map[string]string{"storage_class": "DEEP_ARCHIVE"})
	upload := func(from, target string) (queue.Receipt, error) {
		u := newUpload(t, New(runtime), disk.at(from), to.at(target))
		u.Turn = turn(0, 1)
		return New(runtime).Upload(t.Context(), u, ignore)
	}
	for _, name := range []string{"a", "empty"} {
		first, err := upload(name, name)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := upload(name, name); err != nil || !reflect.DeepEqual(again, first) {
			t.Errorf("%s once more: got %+v, %v; want %+v", name, again, err, first)
		}
	}
	if r, err := upload("other", "a"); err == nil {
		t.Errorf("another file was taken for the one that is there: %+v", r)
	}
	if sent := server.Requests()["PutObject"]; sent != 2 {
		t.Errorf("%d objects were sent, want 2", sent)
	}
}

// Nothing of a damaged file gets a name at the target.
func TestDamagedSealedSource(t *testing.T) {
	t.Parallel()
	files, disk, s3 := New(runtime), localDisk(t), memory(t)
	stored := string(password(1).seal([]byte(text(200_000)), make([]byte, 24)))
	broken := []byte(stored)
	broken[150_000] ^= 1
	for name, content := range map[string]string{"changed": string(broken), "cut": stored[:len(stored)-7], "without a head": "x" + stored[1:], "too short": stored[:20]} {
		disk.write(name, content)
		for _, to := range []*target{disk, s3} {
			for _, seals := range []password{0, 2} {
				u := newUpload(t, files, disk.at(name), to.at("copy"))
				u.Turn = turn(1, seals)
				_, err := files.Upload(t.Context(), u, ignore)
				if wire.CodeOf(err) != wire.CodeRemoteError || err == nil || errors.As(err, new(*queue.ConnectionError)) {
					t.Errorf("%s: got %v", name, err)
				}
				if err := files.Discard(t.Context(), u); err != nil {
					t.Error(err)
				}
				to.wantNone(t, "copy", partial(u))
			}
		}
	}
}

// A new file with a head gets its name only when it is whole.
func TestNewSealedFile(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	head := string(password(1).seal(nil, make([]byte, 24)))
	sftp, _ := sftpServer(t, testssh.Config{})
	s3, _ := objectStore(t, nil)
	disk := localDisk(t)
	for name, to := range map[string]*target{"disk": disk, "sftp": sftp, "webdav": webDAV(t, nil), "s3": s3, "memory": memory(t)} {
		e, err := files.NewFile(t.Context(), to.at("new"), []byte(head))
		if err != nil || e.Path != "new" || e.Size == nil || *e.Size != sealHead {
			t.Errorf("%s: got %+v, %v", name, e, err)
		}
		_, err = files.NewFile(t.Context(), to.at("new"), []byte(strings.Repeat("x", sealHead)))
		wantExists(t, err)
		to.wantFile(t, "new", head)
	}
	if left, err := os.ReadDir(filepath.Clean(disk.root)); err != nil || len(left) != 1 {
		t.Errorf("%v is left, %v", left, err)
	}
}

func proxyTo(t *testing.T, address string) http.Handler {
	t.Helper()
	to, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return httputil.NewSingleHostReverseProxy(to)
}
