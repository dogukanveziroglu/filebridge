package transfer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/teststate"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// openVolume shows a folder as an engine does it, with the gates of a queue, but without a front.
func openVolume(t *testing.T, at wire.Location) volume.View {
	t.Helper()
	files := New(runtime)
	db, err := teststate.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gates, err := queue.Open(db, files, queue.OnePlace{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	common := volume.NewCommon(files, gates)
	t.Cleanup(func() {
		common.Close()
		if err := errors.Join(gates.Close(context.Background()), db.Close()); err != nil {
			t.Error(err)
		}
	})
	return volume.NewView(common, at, rcl.PathToDisk, func(text string) { t.Error(text) })
}

// readFrom looks for a file in the root of a volume, opens it and reads it from a position to its end, as the kernel does it for a program:
// if the file is another one than in the list, it tries once more.
func readFrom(ctx context.Context, v volume.View, name string, from int) (string, error) {
	var r volume.Reader
	for try := 0; ; try++ {
		n, err := v.Look(ctx, v.Root(), name)
		if err != nil {
			return "", fmt.Errorf("look: %w", err)
		}
		if r, err = v.Open(ctx, n); err == nil {
			break
		}
		if wire.CodeOf(err) != wire.CodeChanged || try > 0 {
			return "", fmt.Errorf("open: %w", err)
		}
	}
	defer r.Close()
	var all strings.Builder
	for part := make([]byte, 128<<10); ; {
		n, err := r.ReadAt(ctx, part, int64(from+all.Len()))
		all.Write(part[:n])
		if errors.Is(err, io.EOF) {
			return all.String(), nil
		} else if err != nil {
			return all.String(), fmt.Errorf("read: %w", err)
		}
	}
}

// Several programs at once read files of every kind of server through the core of the volumes, the gates of the queue and the streams.
func TestReadThroughAVolume(t *testing.T) {
	t.Parallel()
	for name, place := range everyPlace(t) {
		if name == "memory" {
			continue // its objects compute their hash without a lock
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, folder := place(t)
			sizes := []int{0, 1, 5000, volume.FirstPart + 1, 3 << 20}
			nameOf := func(size int) string { return fmt.Sprintf("a file with %d", size) }
			for _, size := range sizes {
				at.write(folder+nameOf(size), numbered(size))
			}
			v := openVolume(t, at.at(strings.TrimSuffix(folder, "/")))
			all, err := v.List(t.Context(), v.Root())
			if err != nil || len(all) != len(sizes) {
				t.Errorf("the list: %+v, %v", all, err)
			}
			var programs sync.WaitGroup
			for range 6 {
				programs.Go(func() {
					for range 10 {
						size := sizes[rand.IntN(len(sizes))]
						from := rand.IntN(size+1) * rand.IntN(2)
						if got, err := readFrom(t.Context(), v, nameOf(size), from); err != nil || got != numbered(size)[from:] {
							t.Errorf("%d bytes from %d: got %d, right: %v, %v", size, from, len(got), got == numbered(size)[from:], err)
						}
					}
				})
			}
			programs.Wait()
			if _, err := v.Look(t.Context(), v.Root(), "nothing"); wire.CodeOf(err) != wire.CodePathNotFound {
				t.Errorf("a name that is not there: %v", err)
			}
		})
	}
}

// Lists over FTP describe a link itself, and so do most servers if they are asked for one file. The content is that of what it leads to.
func TestLinkToAFileOverFTP(t *testing.T) {
	t.Parallel()
	places := map[string]func(t *testing.T) *target{}
	for kind, config := range ftpKinds {
		places[kind] = func(t *testing.T) *target { return ftpServer(t, config) }
		places["real "+kind] = func(t *testing.T) *target { return realFTP(t, kind, "") }
	}
	for kind, place := range ftpWithoutLinks {
		places[kind+" without links"] = place
	}
	for name, place := range places {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := place(t)
			sizes := []int{0, 7, 8, 5000, volume.FirstPart + 1} // the path in the second link has 7 bytes too
			linkTo := func(size int) string { return fmt.Sprintf("link to %d", size) }
			for _, size := range sizes {
				song := fmt.Sprintf("music/%d", size)
				at.write(song, numbered(size))
				if err := os.Symlink(song, filepath.Join(at.root, linkTo(size))); err != nil {
					t.Fatal(err)
				}
			}
			v := openVolume(t, at.at(""))
			for _, size := range sizes {
				if got, err := readFrom(t.Context(), v, linkTo(size), 0); err != nil || got != numbered(size) {
					t.Errorf("%d bytes: got %d, right: %v, %v", size, len(got), got == numbered(size), err)
				}
				if got, _, err := New(runtime).Whole(t.Context(), at.at(linkTo(size)), 1<<20); err != nil || string(got) != numbered(size) {
					t.Errorf("%d bytes as a whole: got %d, %v", size, len(got), err)
				}
			}
			// The file behind a link gets other content of the same size. Whoever opens the old version has to hear of it, or programs would
			// get what the kernel has kept.
			for _, size := range sizes[1:] {
				old, err := v.Look(t.Context(), v.Root(), linkTo(size))
				if err != nil {
					t.Fatal(err)
				}
				song, content := fmt.Sprintf("music/%d", size), strings.ToUpper(strings.Repeat("new", size)[:size])
				at.write(song, content)
				later := time.Now().Add(-time.Hour)
				if err := os.Chtimes(filepath.Join(at.root, song), later, later); err != nil {
					t.Fatal(err)
				}
				if r, err := v.Open(t.Context(), old); wire.CodeOf(err) != wire.CodeChanged {
					t.Errorf("%d other bytes: %v", size, err)
					if err == nil {
						r.Close()
					}
				}
				if got, err := readFrom(t.Context(), v, linkTo(size), 0); err != nil || got != content {
					t.Errorf("%d other bytes: got %d, right: %v, %v", size, len(got), got == content, err)
				}
			}
		})
	}
}

// The end of a connection is no answer about a file. So a server that says it is not asked for the list of the whole folder, and a link is
// not taken for a file with the size of the path in it.
func TestEndOfAConnectionIsNoAnswer(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{"with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"]} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ends atomic.Bool
			var lists atomic.Int32
			config.before = func(command, _ string) string {
				switch {
				case command == "SIZE" && ends.CompareAndSwap(true, false):
					return "421 Timeout."
				case command == "LIST", command == "MLSD":
					lists.Add(1)
				}
				return ""
			}
			at, content := ftpServer(t, config), numbered(5000)
			at.write("song", content)
			if err := os.Symlink("song", filepath.Join(at.root, "link")); err != nil {
				t.Fatal(err)
			}
			v := openVolume(t, at.at(""))
			for _, name := range []string{"song", "link"} {
				if _, err := v.Look(t.Context(), v.Root(), name); err != nil {
					t.Fatal(err)
				}
				before := lists.Load()
				ends.Store(true)
				if got, err := readFrom(t.Context(), v, name, 0); err != nil || got != content || ends.Load() {
					t.Errorf("%s: %d bytes, %v", name, len(got), err)
				}
				if n := lists.Load() - before; name == "song" && n != 0 { // a link is another file than in the list, and that needs a look
					t.Errorf("%d lists", n)
				}
			}
		})
	}
}

// The facts about a file say what a server has no command for.
func TestFTPServerWithFactsAndWithoutCommands(t *testing.T) {
	t.Parallel()
	for name, missing := range map[string]string{"without sizes": "SIZE", "without times": "MDTM", "without both": "SIZE MDTM"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := ftpKinds["proftpd"]
			config.before = func(command, _ string) string {
				if command != "" && strings.Contains(missing, command) {
					return "502 unknown"
				}
				return ""
			}
			at, files := ftpServer(t, config), patient()
			for _, size := range []int{0, 7, 5000, volume.FirstPart + 1} {
				at.write("song", numbered(size))
				seen := look(t, files, at.at("song"))
				if got, err := readAll(openAt(t, files, at.at("song"), seen, 0)); err != nil || got != numbered(size) {
					t.Errorf("%d bytes: got %d, %v", size, len(got), err)
				}
			}
			if missing == "MDTM" { // then nobody knows the time of what a link leads to, but its size
				if err := os.Symlink("song", filepath.Join(at.root, "link")); err != nil {
					t.Fatal(err)
				}
				if got, err := readFrom(t.Context(), openVolume(t, at.at("")), "link", 0); err != nil || got != numbered(volume.FirstPart+1) {
					t.Errorf("a link: got %d bytes, %v", len(got), err)
				}
			}
			if err := os.Mkdir(filepath.Join(at.root, "folder"), 0o700); err != nil {
				t.Fatal(err)
			}
			seen := look(t, files, at.at("song"))
			if _, _, err := files.Open(t.Context(), at.at("folder"), seen, 0); err == nil {
				t.Error("a folder can be read")
			}
		})
	}
}

// A few servers say nothing about an open file, but all about its name.
func TestServerThatSaysNothingAboutAnOpenFile(t *testing.T) {
	t.Parallel()
	content := numbered(3 * volume.FirstPart)
	for code, name := range map[uint32]string{2: "no such file", 3: "denied", 4: "failure", 5: "bad message", 8: "unsupported"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const fstat, status = 8, 101
			at := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				if packet[4] == fstat {
					binary.BigEndian.PutUint32(packet[13:], 1<<30) // a file that nobody has opened
				}
				return testssh.Fate{}
			}, OnAnswer: func(request byte, packet []byte) []byte {
				if request == fstat && packet[4] == status {
					binary.BigEndian.PutUint32(packet[9:], code)
				}
				return packet
			}})
			at.write("film", content)
			v := openVolume(t, at.at(""))
			for _, from := range []int{0, 300_001} {
				if got, err := readFrom(t.Context(), v, "film", from); err != nil || got != content[from:] {
					t.Errorf("from %d: %d bytes, right: %v, %v", from, len(got), got == content[from:], err)
				}
			}
		})
	}
}
