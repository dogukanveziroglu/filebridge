package transfer

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
)

// These tests are about files and folders on a dead disk of a healthy server, and about volumes and transfers that share a few connections.

// limitTo sets the option for the number of connections of a server.
func limitTo(t testing.TB, at *target, limit string) {
	t.Helper()
	c, err := connections.Connection(at.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.SetOption(at.id, map[string]string{"ftp": "concurrency", "sftp": "connections"}[c.Type], limit); err != nil {
		t.Fatal(err)
	}
}

// plainCrypt is a lens that leaves the names as they are.
func plainCrypt(t testing.TB, at *target) string {
	t.Helper()
	c, err := connections.Connection(at.id)
	if err != nil {
		t.Fatal(err)
	}
	return connect(t, "crypt", "", map[string]string{
		"remote": at.id + ":" + c.Root, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none", "directory_name_encryption": "false",
	})
}

// lensesOn returns a connection of each kind of lens on one place.
func lensesOn(t testing.TB, at *target) map[string]string {
	t.Helper()
	c, err := connections.Connection(at.id)
	if err != nil {
		t.Fatal(err)
	}
	remote, crypt := at.id+":"+c.Root, plainCrypt(t, at)
	return map[string]string{
		"crypt": crypt, "alias": connect(t, "alias", "", map[string]string{"remote": remote}),
		"chunker":            connect(t, "chunker", "", map[string]string{"remote": remote, "chunk_size": "300k"}),
		"compress":           connect(t, "compress", "", map[string]string{"remote": remote}),
		"hasher":             connect(t, "hasher", "", map[string]string{"remote": remote}),
		"union":              connect(t, "union", "", map[string]string{"upstreams": remote + " " + localDisk(t).id + ":/nothing:ro"}),
		"combine":            connect(t, "combine", "one", map[string]string{"upstreams": "one=" + remote}),
		"chunker over crypt": connect(t, "chunker", "", map[string]string{"remote": crypt + ":", "chunk_size": "300k"}),
	}
}

// holds is a file at a server whose reader keeps a connection.
type holds struct{ fs.Object }

func (o holds) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	return rcl.OpenAlone(ctx, o.Object, options...)
}

// Of two connections, a transfer has one for as long as its file is large. A stream has to get along with the other one.
func TestReadBesideATransfer(t *testing.T) {
	t.Parallel()
	content := numbered(3 << 20)
	for name, place := range map[string]func(t testing.TB) *target{
		"ftp": func(t testing.TB) *target { return ftpServer(t, ftpConfig{}) }, "ftp with facts": func(t testing.TB) *target { return ftpServer(t, ftpKinds["proftpd"]) },
		"ftp with sizes": func(t testing.TB) *target { return ftpServer(t, ftpConfig{hasSizes: true}) },
		"proftpd":        func(t testing.TB) *target { return realFTP(t, "proftpd", "") }, "vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "") },
		"sftp": func(t testing.TB) *target { at, _ := sftpServer(t, testssh.Config{}); return at },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := place(t)
			limitTo(t, at, "2")
			files := patient()
			places := map[string]wire.Location{"itself": at.at("film")}
			at.write("film", content)
			for lens, id := range lensesOn(t, at) {
				path := strings.ReplaceAll(lens, " ", "") + "/film"
				throughRclone(t, id).write(path, content)
				places[lens] = wire.Location{Connection: id, Path: path}
			}
			for lens, place := range places {
				seen := look(t, files, place)
				isOpen, ends, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
				go func() {
					// Each connection to a server belongs to the lens through which it was opened.
					ended <- runtime.Use(t.Context(), []string{place.Connection}, func(ctx context.Context, b []*rcl.Backend) error {
						o, _, err := b[0].Find(ctx, place.Path)
						if err != nil {
							return err
						}
						rcl.Below(o, func(o fs.Object) fs.Object { return holds{o} })
						in, err := rcl.OpenAlone(ctx, o)
						if err != nil {
							return err
						}
						close(isOpen)
						<-ends
						return in.Close()
					})
				}()
				select {
				case <-isOpen:
				case err := <-ended:
					t.Fatalf("%s: the transfer: %v", lens, err)
				}
				for _, from := range []int{0, 1 << 20} {
					if got, err := readAll(openAt(t, files, place, seen, int64(from))); err != nil || got != content[from:] {
						t.Errorf("%s from %d: %d bytes, %v", lens, from, len(got), err)
					}
				}
				close(ends)
				if err := <-ended; err != nil {
					t.Errorf("%s: the transfer: %v", lens, err)
				}
			}
		})
	}
}

// A question about a folder on a dead disk has its connection for itself, and gives it back.
func TestQuestionsAboutADeadFolder(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]func(ctx context.Context, files *Files, at *target) error{
		"space": func(ctx context.Context, files *Files, at *target) error {
			_, err := files.Space(ctx, at.at("dead"))
			return err
		},
		"look": func(ctx context.Context, files *Files, at *target) error {
			_, err := files.Look(ctx, at.at("dead/film"))
			return err
		},
		"folder": func(ctx context.Context, files *Files, at *target) error {
			_, err := files.Folder(ctx, at.at("dead"))
			return err
		},
		"list": func(ctx context.Context, files *Files, at *target) error {
			_, err := files.List(ctx, at.at("dead"))
			return err
		},
	} {
		for _, limit := range []string{"", "2"} {
			t.Run(name+" with the limit "+limit, func(t *testing.T) {
				t.Parallel()
				at, server := sftpServer(t, testssh.Config{})
				if limit != "" {
					limitTo(t, at, limit)
				}
				server.Mkdir("/dead")
				at.write("dead/film", "film")
				at.write("a", "A")
				files := patient()
				up := newUpload(t, files, at.at("a"), localDisk(t).at("copy"))
				server.FreezeFolder("/dead")
				defer server.UnfreezeFolder("/dead")
				for range 3 {
					ctx, cancel := context.WithCancel(t.Context())
					asked := make(chan error, 1)
					held := server.Held()
					go func() { asked <- ask(ctx, files, at) }()
					eventually(t, "the question waits", func() bool { return server.Held() > held })
					if limit == "" {
						// Meanwhile, others go on.
						limited, cancel := context.WithTimeout(t.Context(), 20*time.Second)
						if _, err := files.Upload(limited, up, ignore); err != nil {
							t.Errorf("a copy from another folder: %v", err)
						}
						cancel()
					}
					cancel()
					if err := <-asked; err == nil {
						t.Error("the dead folder has answered")
					}
					eventually(t, "the connection is back", func() bool { return runtime.Left(at.id) == 0 })
				}
				limited, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				if list, err := files.List(limited, at.at("")); err != nil || len(list.Entries) != 2 {
					t.Errorf("then: %+v, %v", list, err)
				}
			})
		}
	}
}

// The same for a file or a folder on an FTP server. rclone would wait for minutes, and with it everybody who needs the same connection.
func TestDeadDiskOfAnFTPServer(t *testing.T) {
	t.Parallel()
	for name, commands := range map[string][]string{
		"with sizes": {"SIZE", "MDTM", "RETR", "after RETR", "LIST", "after LIST"}, "with facts": {"SIZE", "MDTM", "RETR", "after RETR", "MLSD", "after MLSD"},
	} {
		config := map[string]ftpConfig{"with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"]}[name]
		for _, dead := range commands { // "after" means that the server has said that something comes
			t.Run(name+", "+dead, func(t *testing.T) {
				t.Parallel()
				thaw := make(chan struct{})
				var isFrozen atomic.Bool
				var held atomic.Int32
				config := config
				wait := func(command, argument string) {
					if isFrozen.Load() && command == dead && strings.Contains(argument, "dead") {
						held.Add(1)
						<-thaw
					}
				}
				config.before = func(command, argument string) string { wait(command, argument); return "" }
				config.within = func(command, argument string) { wait("after "+command, argument) }
				at := ftpServer(t, config)
				defer close(thaw)
				limitTo(t, at, "2")
				at.write("dead/film", "film")
				at.write("good/a", "A")
				files := patient()
				seen, good := look(t, files, at.at("dead/film")), look(t, files, at.at("good/a"))
				isFrozen.Store(true)
				for range 3 {
					before := held.Load()
					ctx, cancel := context.WithCancel(t.Context())
					asked := make(chan error, 1)
					go func() {
						if strings.HasSuffix(dead, "LIST") || strings.HasSuffix(dead, "MLSD") {
							_, err := files.List(ctx, at.at("dead"))
							asked <- err
							return
						}
						_, _, err := files.Open(ctx, at.at("dead/film"), seen, 0)
						asked <- err
					}()
					eventually(t, "the server is asked", func() bool { return held.Load() > before })
					cancel()
					if err := <-asked; err == nil {
						t.Error("the dead folder has answered")
					}
					eventually(t, "the connection is cut", func() bool { return runtime.Left(at.id) == 0 })
				}
				if got, err := readAll(openAt(t, files, at.at("good/a"), good, 0)); err != nil || got != "A" {
					t.Errorf("then: %q, %v", got, err)
				}
			})
		}
	}
}

// Nobody waits for longer than half a minute for the first bytes, also if the caller could.
func TestOpenEndsByItselfOverFTP(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{"with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"], "without both": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			thaw := make(chan struct{})
			var isFrozen atomic.Bool
			config.before = func(command, _ string) string {
				if isFrozen.Load() && command != "USER" && command != "PASS" {
					<-thaw
				}
				return ""
			}
			at := ftpServer(t, config)
			defer close(thaw)
			at.write("film", "film")
			files := patient()
			seen := look(t, files, at.at("film"))
			isFrozen.Store(true)
			start := time.Now()
			_, _, err := files.Open(t.Context(), at.at("film"), seen, 0)
			wantCode(t, err, wire.CodeRemoteTimeout)
			if took := time.Since(start); took < 25*time.Second || took > 45*time.Second {
				t.Errorf("the error came after %v", took)
			}
		})
	}
}

// Behind a lens, a stream on a dead disk has a connection of its own as well. While it hangs and after its end, all others go on.
func TestDeadFileBehindALens(t *testing.T) {
	t.Parallel()
	content := numbered(8 << 20)
	for _, name := range []string{"crypt", "alias", "chunker", "compress", "hasher", "union", "combine", "chunker over crypt"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, server := sftpServer(t, testssh.Config{})
			files, lens := patient(), throughRclone(t, lensesOn(t, at)[name])
			lens.write("dead/film", content)
			lens.write("good/a", "A")
			film := lens.at("dead/film")
			_, _, _ = files.Whole(t.Context(), lens.at("good/a"), 1) // so that a hasher knows its hash before the copy begins
			up := newUpload(t, files, lens.at("good/a"), localDisk(t).at("copy"))
			s := openAt(t, files, film, look(t, files, film), 0)
			if _, err := io.ReadFull(s, make([]byte, volume.FirstPart+10)); err != nil {
				t.Fatal(err)
			}
			server.FreezeFolder("/dead")
			ended := make(chan error, 1)
			go func() {
				_, err := io.Copy(io.Discard, struct{ io.Reader }{s})
				ended <- err
			}()
			eventually(t, "the stream waits", func() bool { return server.Held() > 0 })
			goesOn := func(when string) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				for range 3 {
					if list, err := files.List(ctx, lens.at("good")); err != nil || len(list.Entries) != 1 {
						t.Errorf("%s: %+v, %v", when, list, err)
					}
				}
				if _, err := files.Upload(ctx, up, ignore); err != nil {
					t.Errorf("%s: a copy: %v", when, err)
				}
			}
			goesOn("while it hangs")
			_ = s.Close()
			if err := <-ended; err == nil {
				t.Error("the film has ended")
			}
			goesOn("after its end")
			if !strings.HasPrefix(name, "ch") && name != "compress" { // which look at the file once more for each part, with a function of rclone
				eventually(t, "its connection is cut", func() bool { return runtime.Left(lens.id) == 0 })
			}
			server.UnfreezeFolder("/dead")
		})
	}
}

// A program stops reading, and the server says nothing about the end of the content. Until the connection is cut because of that, the volume
// must not count it as free.
func TestStreamThatRestsWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]ftpConfig{"with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"]} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			thaw := make(chan struct{})
			var isFrozen atomic.Bool
			config.after = func(command, _ string) bool {
				if isFrozen.Load() && command == "RETR" {
					<-thaw
				}
				return false
			}
			at := ftpServer(t, config)
			defer close(thaw)
			limitTo(t, at, "2")
			at.write("film", strings.Repeat("text", 8<<20)) // more than the buffers of both systems take
			files := New(runtime)
			seen, begin := look(t, files, at.at("film")), make([]byte, volume.FirstPart+10)
			var streams []volume.Stream
			for range 2 {
				s := openAt(t, files, at.at("film"), seen, 0)
				if _, err := io.ReadFull(s, begin); err != nil {
					t.Fatal(err)
				}
				streams = append(streams, s)
			}
			isFrozen.Store(true)
			for _, s := range streams {
				awaits(t, "the stream rests", s.Rests())
			}
			eventually(t, "both count", func() bool { return runtime.Left(at.id) == 2 })
			eventually(t, "both are cut", func() bool { return runtime.Left(at.id) == 0 })
			if list, err := files.List(t.Context(), at.at("")); err != nil || len(list.Entries) != 1 {
				t.Errorf("then: %+v, %v", list, err)
			}
		})
	}
}

// After an error that says nothing about the connection, the server is asked whether it is still there before others get the connection. If
// it is silent just then, the connection is cut, and nobody waits for long.
func TestServerIsSilentWhenAConnectionGoesBack(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]func(t *testing.T, waits func()) (at *target, open func(files *Files, seen wire.Entry) error){
		"sftp": func(t *testing.T, waits func()) (*target, func(files *Files, seen wire.Entry) error) {
			at := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				const realPath = 16
				if packet[4] == realPath {
					waits()
				}
				return testssh.Fate{}
			}})
			return at, func(files *Files, seen wire.Entry) error {
				s := openAt(t, files, at.at("film"), seen, 0)
				at.write("film", "another one")
				_, err := readAll(s)
				return err
			}
		},
		"ftp": func(t *testing.T, waits func()) (*target, func(files *Files, seen wire.Entry) error) {
			at := ftpServer(t, ftpConfig{hasSizes: true, before: func(command, _ string) string {
				if command == "NOOP" {
					waits()
				}
				return ""
			}})
			return at, func(files *Files, seen wire.Entry) error {
				if err := os.Remove(filepath.Join(at.root, "film")); err != nil {
					t.Fatal(err)
				}
				_, _, err := files.Open(t.Context(), at.at("film"), seen, 0)
				return err
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			thaw := make(chan struct{})
			var isSilent atomic.Bool
			var held atomic.Int32
			at, open := place(t, func() {
				if isSilent.CompareAndSwap(true, false) { // the next connection works
					held.Add(1)
					<-thaw
				}
			})
			defer close(thaw)
			limitTo(t, at, "2")
			at.write("film", numbered(2*volume.FirstPart))
			files := patient()
			seen := look(t, files, at.at("film"))
			isSilent.Store(true)
			start := time.Now()
			if err := open(files, seen); err == nil {
				t.Error("the file is still the same one")
			}
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("the error came after %v", took)
			}
			if held.Load() != 1 {
				t.Error("nobody has asked the server, so this proves nothing")
			}
			for range 3 { // more often than there are connections
				if list, err := files.List(t.Context(), at.at("")); err != nil {
					t.Errorf("then: %+v, %v", list, err)
				}
			}
		})
	}
}

// The questions about one name on an FTP server give their connection back too.
func TestQuestionsAboutADeadNameOverFTP(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		config ftpConfig
		dead   string
		ask    func(ctx context.Context, b *rcl.Backend) error
	}{
		"time": {ftpConfig{hasSizes: true}, "MDTM", func(ctx context.Context, b *rcl.Backend) error {
			_, err := b.TimeOnFTP(ctx, "film")
			return err
		}},
		"kind": {ftpKinds["proftpd"], "MLST", func(ctx context.Context, b *rcl.Backend) error {
			_, err := b.KindOnFTP(ctx, "film")
			return err
		}},
		"sure kind": {ftpKinds["proftpd"], "MLST", func(ctx context.Context, b *rcl.Backend) error {
			_, err := b.SureKindOnFTP(ctx, "film")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			thaw := make(chan struct{})
			var isFrozen atomic.Bool
			held := make(chan struct{}, 1)
			test.config.before = func(command, _ string) string {
				if isFrozen.Load() && command == test.dead {
					held <- struct{}{}
					<-thaw
				}
				return ""
			}
			at := ftpServer(t, test.config)
			defer close(thaw)
			at.write("film", "film")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := runtime.UseSoon(ctx, at.id, test.ask); err != nil {
				t.Fatal(err)
			}
			isFrozen.Store(true)
			asked := make(chan error, 1)
			go func() { asked <- runtime.UseSoon(ctx, at.id, test.ask) }()
			<-held
			cancel()
			if err := <-asked; err == nil {
				t.Error("the server has answered")
			}
			eventually(t, "the connection is cut", func() bool { return runtime.Left(at.id) == 0 })
		})
	}
}

// Others use the only connection while somebody reads a file there. If its disk is dead, nobody gets anything any more, and the connection
// must not stay for as long as that lasts. But as long as the server answers others, it stays theirs.
func TestDeadFileOverTheOnlyConnection(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	limitTo(t, at, "1")
	server.Mkdir("/dead")
	server.Mkdir("/good")
	at.write("dead/film", numbered(8<<20))
	at.write("good/a", "A")
	files := patient()
	small := look(t, files, at.at("good/a"))
	s := openAt(t, files, at.at("dead/film"), look(t, files, at.at("dead/film")), 0)
	if _, err := io.ReadFull(s, make([]byte, volume.FirstPart+10)); err != nil {
		t.Fatal(err)
	}
	server.FreezeFolder("/dead")
	defer server.UnfreezeFolder("/dead")
	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, struct{ io.Reader }{s})
		ended <- err
	}()
	eventually(t, "the stream waits", func() bool { return server.Held() > 0 })
	_ = s.Close()
	if err := <-ended; err == nil {
		t.Error("the film has ended")
	}
	for start := time.Now(); server.OpenConnections() > 0; time.Sleep(100 * time.Millisecond) {
		if time.Since(start) > 40*time.Second {
			t.Fatal("the connection is still there")
		}
	}
	if got, err := readAll(openAt(t, files, at.at("good/a"), small, 0)); err != nil || got != "A" {
		t.Errorf("then: %q, %v", got, err)
	}
}

func TestSharedConnectionStaysForOthers(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	limitTo(t, at, "1")
	at.write("film", "film")
	if err := runtime.UseSoon(t.Context(), at.id, func(ctx context.Context, b *rcl.Backend) error {
		life, stop := context.WithCancel(ctx)
		defer stop()
		file, err := b.OpenOnSFTP(life, "film")
		if err != nil {
			return err
		}
		stop() // and the file is still open, as if the server was busy with it alone
		time.Sleep(22 * time.Second)
		_, err = file.ReadAt(make([]byte, 4), 0)
		file.Done(err)
		return err
	}); err != nil {
		t.Errorf("the connection was cut: %v", err)
	}
	if n := server.OpenConnections(); n != 1 {
		t.Errorf("%d connections", n)
	}
}

// A lens asks about a file with functions of rclone, which wait for as long as the disk is dead. If there are only two connections, the
// others get theirs back all the same.
func TestDeadFileBehindALensWithTwoConnections(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	limitTo(t, at, "2")
	files, lens := patient(), throughRclone(t, plainCrypt(t, at))
	lens.write("dead/film", "film")
	lens.write("good/a", "A")
	film, small := look(t, files, lens.at("dead/film")), look(t, files, lens.at("good/a"))
	server.FreezeFolder("/dead")
	defer server.UnfreezeFolder("/dead")
	ctx, cancel := context.WithCancel(t.Context())
	opened := make(chan error, 1)
	go func() {
		_, _, err := files.Open(ctx, lens.at("dead/film"), film, 0)
		opened <- err
	}()
	eventually(t, "the opening waits", func() bool { return server.Held() > 0 })
	cancel()
	if err := <-opened; err == nil {
		t.Error("the dead file has answered")
	}
	together := func() int { return files.Room(lens.at("")).Together }
	eventually(t, "the call counts", func() bool { return together() == 0 })
	for start := time.Now(); together() == 0; time.Sleep(100 * time.Millisecond) {
		if time.Since(start) > 60*time.Second {
			t.Fatal("there is no room any more")
		}
		// Meanwhile a transfer goes on, so the server works.
		if got, err := readAll(openAt(t, files, lens.at("good/a"), small, 0)); err != nil || got != "A" {
			t.Errorf("another file: %q, %v", got, err)
		}
	}
	if got, err := readAll(openAt(t, files, lens.at("good/a"), small, 0)); err != nil || got != "A" {
		t.Errorf("then: %q, %v", got, err)
	}
}

// A call can take the file over in the moment in which nobody has come for it, and right after that, another call can hold the same file.
func TestFileThatIsTakenAtTheLastMoment(t *testing.T) {
	t.Parallel()
	files, at := patient(), wire.Location{Connection: "c", Path: "log"}
	newOpening := func() opening {
		life, stop := context.WithCancelCause(context.Background())
		t.Cleanup(func() { stop(nil) })
		return opening{life: life, stream: newStream(stop, time.Hour)}
	}
	got := make(chan opening, 1)
	first := newOpening()
	go func() {
		next, _ := files.hold(t.Context(), nil, at, wire.Entry{}, first)
		got <- next
	}()
	awaits(t, "the first one holds it", first.rests)
	files.mu.Lock()
	time.Sleep(files.holdsFor + 100*time.Millisecond) // it waits for this lock by now
	mine, taken, other := newOpening(), files.held[at], held{comes: make(chan opening, 1)}
	files.held[at] = other
	files.mu.Unlock()
	taken.comes <- mine
	if next := <-got; next.stream != mine.stream {
		t.Error("nobody opens the file")
	}
	files.mu.Lock()
	defer files.mu.Unlock()
	if files.held[at].comes != other.comes {
		t.Error("the other call does not hold it any more")
	}
}
