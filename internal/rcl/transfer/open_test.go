package transfer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	system "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
)

// numbered is a text in which every place is different, and which can be compressed.
func numbered(size int) string {
	var text strings.Builder
	for i := 0; text.Len() < size; i++ {
		fmt.Fprintf(&text, "%07x\n", i)
	}
	return text.String()[:size]
}

// shown is a line of a list as a volume passes it on to Open.
func shown(e wire.Entry) wire.Entry {
	e.MTime, e.Listed = cmp.Or(e.MTime, e.Listed), nil
	return e
}

// look is what a volume shows of a file.
func look(t testing.TB, files *Files, at wire.Location) wire.Entry {
	t.Helper()
	list, err := files.List(t.Context(), wire.Location{Connection: at.Connection, Path: folderOf(at.Path)})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range list.Entries {
		if entry.Path == at.Path {
			return shown(entry)
		}
	}
	t.Fatalf("%s is not in the list: %+v", at.Path, list)
	return wire.Entry{}
}

// patient returns files whose streams wait for a slow computer.
func patient() *Files {
	files := New(runtime)
	files.restsAfter = time.Hour
	return files
}

func openAt(t testing.TB, files *Files, at wire.Location, seen wire.Entry, from int64) volume.Stream {
	t.Helper()
	s, now, err := files.Open(t.Context(), at, seen, from)
	if err != nil {
		t.Fatalf("Open %s at %d: %v", at.Path, from, err)
	}
	if now.Kind != wire.File || now.Size == nil || *now.Size != *seen.Size || now.Name != seen.Name || now.Path != seen.Path || now.Mode != seen.Mode {
		t.Errorf("Open says %+v, and the list %+v", now, seen)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// readAll reads until the end, and says how it ends.
func readAll(s volume.Stream) (string, error) {
	var all strings.Builder
	_, err := io.Copy(&all, struct{ io.Reader }{s})
	return all.String(), err
}

// everyPlace is a connection of each kind on which files can be read, and the folder for the test in it.
func everyPlace(t *testing.T) map[string]func(t *testing.T) (*target, string) {
	wrapped := func(typ string, base func(t *testing.T) (*target, string), options map[string]string) func(t *testing.T) (*target, string) {
		return func(t *testing.T) (*target, string) {
			below, folder := base(t)
			c, err := connections.Connection(below.id)
			if err != nil {
				t.Fatal(err)
			}
			all := map[string]string{"remote": below.id + ":" + strings.TrimSuffix(c.Root, "/") + "/" + strings.TrimSuffix(folder, "/")}
			for name, value := range options {
				all[name] = value
			}
			return throughRclone(t, connect(t, typ, "", all)), ""
		}
	}
	sftp := func(t *testing.T) (*target, string) { to, _ := sftpServer(t, testssh.Config{}); return to, "" }
	simple := func(make func(t testing.TB) *target) func(t *testing.T) (*target, string) {
		return func(t *testing.T) (*target, string) { return make(t), "" }
	}
	s3 := simple(func(t testing.TB) *target { to, _ := objectStore(t, nil); return to })
	dav := simple(func(t testing.TB) *target { return webDAV(t, nil) })
	ftp := func(config ftpConfig) func(t *testing.T) (*target, string) {
		return simple(func(t testing.TB) *target { return ftpServer(t, config) })
	}
	crypt := map[string]string{"password": obscure.MustObscure("crypt-pass-1")}
	return map[string]func(t *testing.T) (*target, string){
		"disk":                simple(localDisk),
		"sftp":                sftp,
		"OpenSSH":             simple(func(t testing.TB) *target { return openSSH(t, nil) }),
		"OpenSSH behind":      simple(openSSHBehind),
		"webdav":              dav,
		"s3":                  s3,
		"s3 of rclone":        simple(func(t testing.TB) *target { return s3Bucket(t, nil, nil) }),
		"memory":              simple(memory),
		"smb":                 simple(func(t testing.TB) *target { return smbShare(t, "data", nil) }),
		"ftp":                 ftp(ftpConfig{}),
		"ftp with facts":      ftp(ftpKinds["proftpd"]),
		"ftp with sizes":      ftp(ftpConfig{hasSizes: true}),
		"real vsftpd":         simple(func(t testing.TB) *target { return realFTP(t, "vsftpd", "") }),
		"real proftpd":        simple(func(t testing.TB) *target { return realFTP(t, "proftpd", "") }),
		"real pure-ftpd":      simple(func(t testing.TB) *target { return realFTP(t, "pure-ftpd", "") }),
		"alias over sftp":     wrapped("alias", sftp, nil),
		"crypt over sftp":     wrapped("crypt", sftp, crypt),
		"crypt over webdav":   wrapped("crypt", dav, crypt),
		"crypt over s3":       wrapped("crypt", s3, crypt),
		"crypt over a disk":   wrapped("crypt", simple(localDisk), crypt),
		"crypt over ftp":      wrapped("crypt", ftp(ftpConfig{}), crypt),
		"chunker over sftp":   wrapped("chunker", sftp, map[string]string{"chunk_size": "300k"}),
		"chunker over webdav": wrapped("chunker", dav, map[string]string{"chunk_size": "300k"}),
		"compress over sftp":  wrapped("compress", sftp, nil),
		"hasher over sftp":    wrapped("hasher", sftp, nil),
		"union": func(t *testing.T) (*target, string) {
			one, two := webDAV(t, nil), localDisk(t)
			return throughRclone(t, connect(t, "union", "", map[string]string{"upstreams": one.id + ": " + two.id + ":" + two.root + ":ro"})), ""
		},
		"combine": func(t *testing.T) (*target, string) {
			one, two := webDAV(t, nil), localDisk(t)
			return throughRclone(t, connect(t, "combine", "", map[string]string{"upstreams": "a=" + one.id + ": b=" + two.id + ":" + two.root})), "a/"
		},
	}
}

func TestReadEverywhere(t *testing.T) {
	t.Parallel()
	for name, place := range everyPlace(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, folder := place(t)
			files := patient()
			// Every place at which a stream does something else.
			for _, size := range []int{0, 1, volume.FirstPart - 1, volume.FirstPart, volume.FirstPart + 1, volume.FirstPart + volume.MostStored + 5} {
				content, path := numbered(size), fmt.Sprintf("%s1%%20 fïle & #%d+", folder, size)
				at.write(path, content)
				seen := look(t, files, at.at(path))
				for _, from := range []int{0, 1, size / 2, size - 1, size} {
					if from < 0 || from > size {
						continue
					}
					s := openAt(t, files, at.at(path), seen, int64(from))
					if got, err := readAll(s); err != nil || got != content[from:] {
						t.Errorf("%s from %d: %d bytes, right: %v, %v", path, from, len(got), got == content[from:], err)
					}
					awaits(t, "the stream rests at the end", s.Rests())
				}
			}
			content, path := numbered(3<<20), folder+"large"
			at.write(path, content)
			seen, random := look(t, files, at.at(path)), rand.New(rand.NewPCG(1, 2))
			atOnce := 4
			if name == "memory" {
				atOnce = 1 // its objects compute their hash without a lock
			}
			var line sync.WaitGroup
			for range atOnce {
				seed := random.Uint64()
				line.Go(func() {
					random := rand.New(rand.NewPCG(seed, 0))
					for range 50 {
						from := random.IntN(len(content))
						s, _, err := files.Open(t.Context(), at.at(path), seen, int64(from))
						if err != nil {
							t.Errorf("Open at %d: %v", from, err)
							return
						}
						for range 5 {
							if from == len(content) {
								break
							}
							got := make([]byte, 1+random.IntN(min(len(content)-from, 1<<(1+random.IntN(20)))))
							if _, err := io.ReadFull(s, got); err != nil || string(got) != content[from:from+len(got)] {
								t.Errorf("%d bytes from %d: right: %v, %v", len(got), from, string(got) == content[from:from+len(got)], err)
							}
							from += len(got)
						}
						_ = s.Close()
					}
				})
			}
			line.Wait()
		})
	}
}

// A page with one file, whose answers a test can change.
func pageWith(t *testing.T, content func() (string, time.Time), answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<a href=\"%s\">file</a>\n", url.PathEscape("file"))
			return
		}
		if answer != nil && answer(w, r) {
			return
		}
		text, changed := content()
		http.ServeContent(w, r, "", changed, strings.NewReader(text))
	}))
	t.Cleanup(server.Close)
	return wire.Location{Connection: connect(t, "http", "", map[string]string{"url": server.URL}), Path: "file"}
}

func TestServerThatIgnoresRanges(t *testing.T) {
	t.Parallel()
	files, content := patient(), numbered(3<<20)
	server := webServer(t, true, map[string]string{"file": content})
	page := wire.Location{Connection: connect(t, "http", "", map[string]string{"url": server.URL}), Path: "file"}
	dav := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool { r.Header.Del("Range"); return false })
	dav.write("file", content)
	large := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Range") == fmt.Sprintf("bytes=%d-%d", volume.FirstPart, len(content)-1) {
			r.Header.Del("Range")
		}
		return false
	})
	large.write("file", content)
	crypt := func(remote string) string {
		return connect(t, "crypt", "", map[string]string{"remote": remote, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none"})
	}
	disk := localDisk(t)
	throughRclone(t, crypt(disk.id+":"+disk.root)).write("file", content)
	secret, _ := disk.read("file")
	lens := crypt(connect(t, "http", "", map[string]string{"url": webServer(t, true, map[string]string{"file": secret}).URL}) + ":")
	for name, at := range map[string]wire.Location{
		"http": page, "webdav": dav.at("file"), "webdav, if it is a large one": large.at("file"),
		"crypt over http": {Connection: lens, Path: "file"},
	} {
		t.Run(name, func(t *testing.T) {
			seen := look(t, files, at)
			for _, from := range []int{0, 1, 1 << 20, len(content) - 10, len(content)} {
				s := openAt(t, files, at, seen, int64(from))
				if got, err := readAll(s); err != nil || got != content[from:] {
					t.Errorf("from %d: %d bytes, right: %v, %v", from, len(got), got == content[from:], err)
				}
			}
		})
	}
}

// Nobody waits until a program gets something from the end of a film.
func TestServerThatIgnoresRangesInALargeFile(t *testing.T) {
	t.Parallel()
	const size = mostDropped + 2<<20
	var sent atomic.Int64
	changed := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	at := pageWith(t, func() (string, time.Time) { return "", time.Time{} }, func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		w.Header().Set("Last-Modified", changed)
		if r.Method == http.MethodGet {
			for block := make([]byte, 1<<20); ; {
				n, err := w.Write(block)
				if sent.Add(int64(n)); err != nil || n == 0 {
					break
				}
			}
		}
		return true
	})
	files := patient()
	seen := look(t, files, at)
	_, _, err := files.Open(t.Context(), at, seen, mostDropped+1)
	wantCode(t, err, wire.CodeRemoteError)
	if n := sent.Load(); n > 32<<20 {
		t.Errorf("the server has sent %d bytes in vain", n)
	}
}

func TestServerWithOtherSizes(t *testing.T) {
	t.Parallel()
	const size = volume.FirstPart * 3
	content, changed := numbered(size), time.Now().Add(-time.Hour)
	for name, test := range map[string]struct {
		from  int64
		get   func(w http.ResponseWriter, r *http.Request) // the answer to a GET
		bytes int                                          // how many can come before the error
	}{
		"ends in the first part": {from: 0, get: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, content[:1000])
		}},
		"ends after the first part": {from: 0, bytes: size - 1000, get: func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != fmt.Sprintf("bytes=0-%d", volume.FirstPart-1) {
				content := content[volume.FirstPart : size-1000]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", volume.FirstPart, size-1, size))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, content)
				return
			}
			http.ServeContent(w, r, "", changed, strings.NewReader(content))
		}},
		"sends more than the file has": {from: size - 100, get: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, content[size-100:]+"and more")
		}},
		"sends another part": {from: volume.FirstPart, get: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", volume.FirstPart-1, size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, content[:volume.FirstPart])
		}},
	} {
		t.Run(name, func(t *testing.T) {
			at := pageWith(t, func() (string, time.Time) { return content, changed }, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet {
					w.Header().Set("Last-Modified", changed.UTC().Format(http.TimeFormat))
					test.get(w, r)
				}
				return r.Method == http.MethodGet
			})
			files := patient()
			s, _, err := files.Open(t.Context(), at, look(t, files, at), test.from)
			got := ""
			if err == nil {
				got, err = readAll(s)
			}
			wantCode(t, err, wire.CodeRemoteError)
			if len(got) >= size-int(test.from) || len(got) > test.bytes {
				t.Errorf("a program has got %d bytes", len(got))
			}
		})
	}
}

// A server may send the whole file in place of any part, and not each time: two servers can have one address, or a cache has run out.
// Then the start of the file must not come as its middle.
func TestServerThatIgnoresSomeRanges(t *testing.T) {
	t.Parallel()
	content, changed := numbered(4*volume.FirstPart), time.Now().Add(-time.Hour)
	for name, ignores := range map[string]func(number int32) bool{
		"every second one": func(number int32) bool { return number%2 == 0 },
		"after the first":  func(number int32) bool { return number > 1 },
		"the first":        func(number int32) bool { return number == 1 },
	} {
		for kind, place := range map[string]func(t *testing.T, isIgnored func(r *http.Request) bool) wire.Location{
			"http": func(t *testing.T, isIgnored func(r *http.Request) bool) wire.Location {
				return pageWith(t, func() (string, time.Time) { return content, changed }, func(_ http.ResponseWriter, r *http.Request) bool {
					if isIgnored(r) {
						r.Header.Del("Range")
					}
					return false
				})
			},
			"webdav": func(t *testing.T, isIgnored func(r *http.Request) bool) wire.Location {
				at := webDAV(t, func(_ string, _ http.ResponseWriter, r *http.Request) bool {
					if isIgnored(r) {
						r.Header.Del("Range")
					}
					return false
				})
				at.write("file", content)
				return at.at("file")
			},
			"s3": func(t *testing.T, isIgnored func(r *http.Request) bool) wire.Location {
				at := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
					if !isIgnored(r) {
						next.ServeHTTP(w, r)
						return
					}
					part := httptest.NewRecorder()
					next.ServeHTTP(part, r) // whose signature is about the range too
					maps.Copy(w.Header(), part.Header())
					w.Header().Del("Content-Range")
					w.Header().Set("Content-Length", fmt.Sprint(len(content)))
					_, _ = io.WriteString(w, content)
				})
				at.write("file", content)
				return at.at("file")
			},
		} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				var asked atomic.Int32
				at := place(t, func(r *http.Request) bool {
					return r.Method == http.MethodGet && r.Header.Get("Range") != "" && ignores(asked.Add(1))
				})
				files := patient()
				seen := look(t, files, at)
				for _, from := range []int{0, 1, volume.FirstPart, len(content) - 10} {
					asked.Store(0)
					if got, err := readAll(openAt(t, files, at, seen, int64(from))); err != nil || got != content[from:] {
						t.Errorf("from %d: %d bytes, right: %v, %v", from, len(got), strings.HasPrefix(content[from:], got), err)
					}
					if n := asked.Load(); n > 2 { // the library for S3 would repeat a request that it takes for a lost one
						t.Errorf("from %d: %d requests for a part", from, n)
					}
				}
			})
		}
	}
}

// A server ends its answer too early, and nothing in it says so. The function gets only a part, and what it says about that is no answer: an
// encrypted file would look like a damaged one.
func TestReadingOfAPart(t *testing.T) {
	t.Parallel()
	const content = "some text"
	left := len(content)
	server := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet {
			return false
		}
		_ = http.NewResponseController(w).Flush() // so the answer has no length
		_, _ = io.WriteString(w, content[:left])
		return true
	})
	server.write("file", content)
	files, at := patient(), server.at("file")
	seen := look(t, files, at)
	broken := errors.New("it does not open")
	read := func(all bool) error {
		return files.Read(t.Context(), at, seen, func(in io.Reader) error {
			if all {
				_, _ = io.Copy(io.Discard, in)
			} else {
				_, _ = io.ReadFull(in, make([]byte, 1))
			}
			return broken
		})
	}
	for _, all := range []bool{true, false} {
		if err := read(all); !errors.Is(err, broken) {
			t.Errorf("with the whole file, read to its end: %v: got %v", all, err)
		}
	}
	left = 4
	wantCode(t, read(true), wire.CodeChanged)
}

func TestStoreThatSendsAnotherPart(t *testing.T) {
	t.Parallel()
	content := numbered(3 * volume.FirstPart)
	at := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Range") == "" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", volume.FirstPart-1, len(content)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, content[:volume.FirstPart])
	})
	at.write("file", content)
	files := patient()
	_, _, err := files.Open(t.Context(), at.at("file"), look(t, files, at.at("file")), volume.FirstPart)
	wantCode(t, err, wire.CodeRemoteError)
}

// A part without a position can have the right length and the wrong bytes. Ask again from the start.
func TestServerThatDoesNotSayWhichPartItSends(t *testing.T) {
	t.Parallel()
	content, changed := numbered(4*volume.FirstPart), time.Now().Add(-time.Hour)
	crypt := func(remote string) string {
		return connect(t, "crypt", "", map[string]string{"remote": remote, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none"})
	}
	disk := localDisk(t)
	throughRclone(t, crypt(disk.id+":"+disk.root)).write("file", content)
	secret, _ := disk.read("file")
	for kind, place := range map[string]func(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location{
		"http": func(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location {
			return pageWith(t, func() (string, time.Time) { return content, changed }, answer)
		},
		"crypt over http": func(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location {
			at := pageWith(t, func() (string, time.Time) { return secret, changed }, answer)
			return wire.Location{Connection: crypt(at.Connection + ":"), Path: "file"}
		},
		"webdav": func(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location {
			at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool { return answer(w, r) })
			at.write("file", content)
			return at.at("file")
		},
		"s3": func(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) wire.Location {
			at := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
					said := httptest.NewRecorder()
					next.ServeHTTP(said, r)
					for _, name := range []string{"Etag", "Last-Modified"} {
						w.Header().Set(name, said.Header().Get(name))
					}
				}
				if !answer(w, r) {
					next.ServeHTTP(w, r)
				}
			})
			at.write("file", content)
			return at.at("file")
		},
	} {
		for name, test := range map[string]struct{ isRight, hasLength bool }{
			"the right one": {isRight: true, hasLength: true}, "the right one, without its length": {isRight: true},
			"the whole file": {hasLength: true}, "the whole file, without its length": {},
		} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				var parts, whole atomic.Int32
				served := content
				if strings.HasPrefix(kind, "crypt") {
					served = secret
				}
				at := place(t, func(w http.ResponseWriter, r *http.Request) bool {
					var from, last int
					if r.Method != http.MethodGet {
						return false
					} else if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &from, &last); err != nil {
						whole.Add(1)
						return false
					}
					if w.Header().Get("Last-Modified") == "" {
						w.Header().Set("Last-Modified", changed.UTC().Format(http.TimeFormat))
					}
					part := served[from : last+1]
					switch {
					case test.isRight:
					case parts.Add(1) == 1:
						w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, last, len(served)))
					default:
						part = served
					}
					if test.hasLength {
						w.Header().Set("Content-Length", fmt.Sprint(len(part)))
					}
					w.WriteHeader(http.StatusPartialContent)
					w.(http.Flusher).Flush()
					_, _ = io.WriteString(w, part)
					return true
				})
				files := patient()
				seen := look(t, files, at)
				for _, from := range []int{0, 1, volume.FirstPart, len(content) - 10} {
					parts.Store(0)
					whole.Store(0)
					if got, err := readAll(openAt(t, files, at, seen, int64(from))); err != nil || got != content[from:] {
						t.Errorf("from %d: %d bytes, right: %v, %v", from, len(got), strings.HasPrefix(content[from:], got), err)
					}
					if test.isRight && whole.Load() == 0 {
						t.Errorf("from %d: the server never sent the whole file", from)
					}
				}
			})
		}
	}
}

// A server sends as many bytes as requested, but takes them from the wrong end.
func TestWrongPartOfTheRightLength(t *testing.T) {
	t.Parallel()
	content := numbered(3 * volume.FirstPart)
	for _, status := range []int{http.StatusPartialContent, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
				var first, last int
				if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &last); err != nil {
					return false
				}
				size, start := last-first+1, 0
				if first == 0 {
					start = len(content) - size
				}
				if status == http.StatusOK {
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+size-1, len(content)))
				}
				w.Header().Set("Content-Length", strconv.Itoa(size))
				w.WriteHeader(status)
				_, _ = io.WriteString(w, content[start:start+size])
				return true
			})
			at.write("file", content)
			files := patient()
			seen := look(t, files, at.at("file"))
			for _, from := range []int64{0, volume.FirstPart, int64(len(content)) - 10} {
				got, err := readAll(openAt(t, files, at.at("file"), seen, from))
				if err != nil || got != content[from:] {
					t.Errorf("from %d: wrong part or error %v", from, err)
				}
			}
		})
	}
}

// A connection breaks at exactly the size of the file. The response still has a byte outstanding.
func TestReadFailsAtTheLastByte(t *testing.T) {
	t.Parallel()
	for _, size := range []int{12, volume.FirstPart + 300} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			content := numbered(size)
			at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				w.Header().Set("Content-Length", strconv.Itoa(size+1))
				_, _ = io.WriteString(w, content)
				return true
			})
			at.write("file", content)
			files := patient()
			seen := look(t, files, at.at("file"))
			for _, from := range []int64{0, 3} {
				s, _, err := files.Open(t.Context(), at.at("file"), seen, from)
				got := ""
				if err == nil {
					got, err = readAll(s)
					_ = s.Close()
				}
				if err == nil || len(got) >= size-int(from) {
					t.Errorf("from %d: got %d bytes, %v", from, len(got), err)
				}
			}
		})
	}
}

// A server that sends only whole files sends more than it says that the file has. Also whoever reads its end has to hear that.
func TestServerThatIgnoresRangesAndSendsMore(t *testing.T) {
	t.Parallel()
	dav := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ABCD-EXTRA")
		}
		return r.Method == http.MethodGet
	})
	dav.write("file", "ABCD")
	ftp := ftpServer(t, ftpConfig{hasSizes: true, before: func(command, _ string) string {
		return map[string]string{"SIZE": "213 4", "REST": "350 from there"}[command]
	}})
	ftp.write("file", "ABCD-EXTRA")
	for name, at := range map[string]*target{"webdav": dav, "ftp": ftp} {
		files := patient()
		seen := look(t, files, at.at("file"))
		seen.Size = new(int64(4))
		s, _, err := files.Open(t.Context(), at.at("file"), seen, 1)
		if err == nil {
			got, readErr := readAll(s)
			t.Errorf("%s: a program gets %q, %v", name, got, readErr)
		} else if code := wire.CodeOf(err); code != wire.CodeRemoteError && code != wire.CodeChanged { // the list has the other size
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Somebody writes into a file after it was opened. Whoever reads it meanwhile must not get a mix of both versions, or the new one for the old
// one, without an error.
func TestFileIsWrittenWhileItIsReadOverSFTP(t *testing.T) {
	t.Parallel()
	const size = 4 * volume.FirstPart
	old, other := strings.Repeat("old\n", size/4), strings.Repeat("NEW\n", size/4)
	for name, test := range map[string]struct {
		size, from int
		place      uint64 // the server is asked for the file from there on when that happens
		content    string
	}{
		"a small one": {size: 100, content: other[:100]}, "the first part": {size: size, content: other},
		"a part from the middle":     {size: size, from: volume.FirstPart, place: volume.FirstPart, content: other},
		"the rest":                   {size: size, place: size - volume.FirstPart, content: other},
		"the rest, and it is longer": {size: size, place: size - volume.FirstPart, content: other + "more"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			var isArmed atomic.Bool
			at := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				const read = 5
				if packet[4] == read && binary.BigEndian.Uint64(packet[len(packet)-12:]) >= test.place && isArmed.CompareAndSwap(true, false) {
					if err := os.WriteFile(filepath.Join(root, "file"), []byte(test.content), 0o600); err != nil {
						t.Error(err)
					}
				}
				return testssh.Fate{}
			}})
			at.write("file", old[:test.size])
			before := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(root, "file"), before, before); err != nil {
				t.Fatal(err)
			}
			files := patient()
			seen := look(t, files, at.at("file"))
			isArmed.Store(true)
			s, _, err := files.Open(t.Context(), at.at("file"), seen, int64(test.from))
			got := ""
			if err == nil {
				got, err = readAll(s)
			}
			if isArmed.Load() {
				t.Fatal("nobody has written into the file")
			}
			wantCode(t, err, wire.CodeChanged)
			if len(got) >= test.size-test.from || int(test.place) == test.from && got != "" { // of a long file, the last bytes are missing
				t.Errorf("a program has got %d bytes", len(got))
			}
		})
	}
}

// The same on every other server that sends a file while somebody can write into it. The program has a part of the old version by then, and
// hears at the end that the rest is not of the same one.
func TestFileIsWrittenWhileItsEndIsRead(t *testing.T) {
	t.Parallel()
	const size = 8 << 20
	old, other := strings.Repeat("old\n", size/4), strings.Repeat("NEW\n", size/4)
	for name, place := range map[string]func(t testing.TB) *target{
		"disk": localDisk, "webdav": func(t testing.TB) *target { return webDAV(t, nil) }, "smb": func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"combine over sftp": func(t testing.TB) *target {
			at := openSSH(t, nil)
			return onDisk(t, lensesOn(t, at)["combine"], at.root)
		},
		"http": func(t testing.TB) *target {
			root := t.TempDir()
			server := httptest.NewServer(http.FileServer(http.Dir(root)))
			t.Cleanup(server.Close)
			return onDisk(t, connect(t, "http", "", map[string]string{"url": server.URL}), root)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, files := place(t), patient()
			at.write("file", old)
			onServer, before := filepath.Join(at.root, "file"), time.Now().Add(-time.Hour)
			if err := os.Chtimes(onServer, before, before); err != nil {
				t.Fatal(err)
			}
			s := openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)
			begin := make([]byte, volume.FirstPart+1000)
			if _, err := io.ReadFull(s, begin); err != nil || string(begin) != old[:len(begin)] {
				t.Fatalf("the beginning is another one, or %v", err)
			}
			file, err := os.OpenFile(onServer, os.O_WRONLY, 0) // and never empty, or the stream could end early
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(file, other); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := readAll(s)
			wantCode(t, err, wire.CodeChanged)
			if len(begin)+len(got) >= size {
				t.Error("a program has got the last bytes")
			}
		})
	}
}

// A file with the size 0 that has content is one of those that a system makes when somebody reads them.
func TestFileThatSaysItIsEmpty(t *testing.T) {
	t.Parallel()
	files, changed := patient(), time.Now().Add(-time.Hour)
	at := pageWith(t, func() (string, time.Time) { return "", changed }, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "content")
		}
		return r.Method == http.MethodGet
	})
	_, _, err := files.Open(t.Context(), at, look(t, files, at), 0)
	wantCode(t, err, wire.CodeRemoteError)

	if _, err := os.Stat("/proc/version"); err != nil {
		return
	}
	proc := openSSHOn(t, "/proc", nil)
	_, _, err = files.Open(t.Context(), proc.at("version"), look(t, files, proc.at("version")), 0)
	if wire.CodeOf(err) != wire.CodeChanged { // the system can give it a new time each time
		wantCode(t, err, wire.CodeRemoteError)
	}
}

func TestFileThatHasChanged(t *testing.T) {
	t.Parallel()
	for name, place := range everyPlace(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, folder := place(t)
			files, path, old := patient(), folder+"file", numbered(volume.FirstPart*2)
			at.write(path, old)
			seen := look(t, files, at.at(path))
			at.write(path, old+"more")
			_, now, err := files.Open(t.Context(), at.at(path), seen, 0)
			wantCode(t, err, wire.CodeChanged)
			if now.Size == nil || *now.Size != volume.FirstPart*2+4 {
				t.Errorf("the server says %+v", now)
			}
			s := openAt(t, files, at.at(path), now, 5)
			// Between the first part and the rest, another file gets the name.
			at.write(path, old[5:]+strings.Repeat("new", 100))
			got, err := readAll(s)
			if whole := (old + "more")[5:]; err == nil && got != whole || !strings.HasPrefix(whole, got) {
				t.Errorf("got %d bytes that are not of the old file, and %v", len(got), err)
			} else if err != nil && wire.CodeOf(err) != wire.CodeChanged && wire.CodeOf(err) != wire.CodeRemoteError {
				t.Errorf("got error %v", err)
			}
			if err := os.Remove(filepath.Join(at.root, filepath.FromSlash(path))); at.root == "" || err != nil {
				return // there is no way to delete it past rclone
			}
			_, _, err = files.Open(t.Context(), at.at(path), seen, 0)
			if !rcl.IsUnseen(err) { // as with most FTP servers
				wantCode(t, err, wire.CodePathNotFound)
			}
			if err := os.Mkdir(filepath.Join(at.root, filepath.FromSlash(path)), 0o700); err != nil {
				t.Fatal(err)
			}
			_, now, err = files.Open(t.Context(), at.at(path), seen, 0)
			wantCode(t, err, wire.CodeChanged)
			if now.Kind != wire.Folder {
				t.Errorf("the server says %+v", now)
			}
		})
	}
}

// A program reads a file in several streams. What the first one says about the file holds for all of them, or it would get the end of
// another file of the same size.
func TestOneOpenFileIsOneVersion(t *testing.T) {
	t.Parallel()
	for name, place := range everyPlace(t) {
		if name == "memory" || name == "ftp" || name == "crypt over ftp" {
			continue // the first one replaces nothing, and the others know only the day of a change
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, folder := place(t)
			files, path, size := patient(), folder+"file", 3*volume.FirstPart
			at.write(path, strings.Repeat("old\n", size/4))
			seen := look(t, files, at.at(path))
			s, now, err := files.Open(t.Context(), at.at(path), seen, 0)
			if err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			_ = openAt(t, files, at.at(path), now, volume.FirstPart).Close() // nothing has changed yet
			time.Sleep(1100 * time.Millisecond)                              // most servers know only whole seconds
			at.write(path, strings.Repeat("NEW\n", size/4))
			_, now, err = files.Open(t.Context(), at.at(path), now, volume.FirstPart)
			wantCode(t, err, wire.CodeChanged)
			if got, err := readAll(openAt(t, files, at.at(path), now, volume.FirstPart)); err != nil || got != strings.Repeat("NEW\n", size/4-volume.FirstPart/4) {
				t.Errorf("then: got %d bytes, %v", len(got), err)
			}
		})
	}
}

// The beginning of 1970 is a time as every other one here, although lists take it for "unknown": some systems for packages give it to all
// their files.
func TestFileFrom1970IsAnotherOne(t *testing.T) {
	t.Parallel()
	const size = 3 * volume.FirstPart
	old, other := strings.Repeat("old\n", size/4), strings.Repeat("NEW\n", size/4)
	var servingHTTP sync.RWMutex
	for name, place := range map[string]func(t testing.TB) *target{
		"disk": localDisk, "OpenSSH": func(t testing.TB) *target { return openSSH(t, nil) }, "webdav": func(t testing.TB) *target { return webDAV(t, nil) },
		"smb": func(t testing.TB) *target { return smbShare(t, "data", nil) }, "vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "") },
		"proftpd": func(t testing.TB) *target { return realFTP(t, "proftpd", "") }, "pure-ftpd": func(t testing.TB) *target { return realFTP(t, "pure-ftpd", "") },
		"ftp with facts": func(t testing.TB) *target { return ftpServer(t, ftpKinds["proftpd"]) },
		"http": func(t testing.TB) *target {
			root := t.TempDir()
			files := http.FileServer(http.Dir(root))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				servingHTTP.RLock()
				defer servingHTTP.RUnlock()
				files.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			return onDisk(t, connect(t, "http", "", map[string]string{"url": server.URL}), root)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, files := place(t), patient()
			replace := func(content string, mtime time.Time) {
				t.Helper()
				// The client can have the last byte of a range before FileServer closes the file. Windows refuses the rename until then.
				if name == "http" {
					servingHTTP.Lock()
					defer servingHTTP.Unlock()
				}
				at.write("new", content)
				from := filepath.Join(at.root, "new")
				if err := os.Chtimes(from, mtime, mtime); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(from, filepath.Join(at.root, "file")); err != nil {
					t.Fatal(err)
				}
			}
			epoch, before := time.Unix(0, 0), time.Now().Add(-24*time.Hour)
			replace(old, before)
			seen := look(t, files, at.at("file"))
			s, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
			if err == nil {
				_ = s.Close()
			} else {
				wantCode(t, err, wire.CodeChanged) // the minute of a list can be that of another zone
			}
			s = openAt(t, files, at.at("file"), now, 0)
			replace(other, epoch)
			if got, err := readAll(s); err == nil && got != old || !strings.HasPrefix(old, got) {
				t.Errorf("one stream has %d bytes that are not all of the old file, and %v", len(got), err)
			}
			_, now, err = files.Open(t.Context(), at.at("file"), now, volume.FirstPart)
			wantCode(t, err, wire.CodeChanged)
			_ = openAt(t, files, at.at("file"), now, volume.FirstPart).Close() // which is this one
			_ = openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0).Close()
			replace(old, before)
			_, _, err = files.Open(t.Context(), at.at("file"), now, volume.FirstPart)
			wantCode(t, err, wire.CodeChanged)
		})
	}
}

// chunker and compress ask for the later parts of a file while somebody reads it, by a name that another file can have by then.
func TestFileIsReplacedWhileItsPartsAreRead(t *testing.T) {
	needsDiskOfUnix(t)
	t.Parallel()
	const size = 4 << 20
	old, other := strings.Repeat("old\n", size/4), strings.Repeat("NEW\n", size/4)
	for name, place := range map[string]func(t testing.TB) *target{
		"sftp": func(t testing.TB) *target { at, _ := sftpServer(t, testssh.Config{}); return at }, "webdav": func(t testing.TB) *target { return webDAV(t, nil) },
		"ftp with sizes": func(t testing.TB) *target { return ftpServer(t, ftpConfig{hasSizes: true}) }, "ftp with facts": func(t testing.TB) *target { return ftpServer(t, ftpKinds["proftpd"]) },
	} {
		for _, kind := range []string{"chunker", "compress", "chunker over crypt"} {
			t.Run(kind+" over "+name, func(t *testing.T) {
				t.Parallel()
				server := place(t)
				writer, files := throughRclone(t, lensesOn(t, server)[kind]), patient()
				if c, err := connections.Connection(server.id); err != nil {
					t.Fatal(err)
				} else if c.Type != "webdav" { // the reader has only one connection, but others write as well
					server = &target{id: connect(t, c.Type, c.Root, maps.Clone(c.Options))}
					limitTo(t, server, "1")
				}
				at := throughRclone(t, lensesOn(t, server)[kind])
				writer.write("file", old)
				if got, err := readAll(openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)); err != nil || got != old {
					t.Errorf("before: %d bytes, %v", len(got), err)
				}
				s := openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)
				begin := make([]byte, volume.FirstPart+1000)
				if _, err := io.ReadFull(s, begin); err != nil {
					t.Fatal(err)
				}
				// With one connection, nobody can look at the file between the question for a part and its first bytes. So the change has to
				// come when the stream has read ahead as far as it does.
				ahead := s.(*stream)
				eventually(t, "the stream waits for its reader", func() bool {
					ahead.mu.Lock()
					defer ahead.mu.Unlock()
					return ahead.kept == volume.MostStored
				})
				time.Sleep(1100 * time.Millisecond) // most servers know only whole seconds
				writer.write("file", other)
				rest, err := readAll(s)
				if got := string(begin) + rest; got != old[:len(got)] || err == nil && len(got) != size {
					t.Errorf("got %d bytes, %d of them new, and %v", len(got), 4*strings.Count(got, "NEW\n"), err)
				}
			})
		}
	}
}

// Many programs keep the time of a file with an object, and another one can have the same. So only the time of the store says that it is
// another one.
func TestObjectWithTheTimeOfAnother(t *testing.T) {
	t.Parallel()
	at, server := objectStore(t, nil)
	files, size := patient(), 2*volume.FirstPart
	write := func(line string) {
		server.Put("file", strings.Repeat(line, size/len(line)))
		server.Change("file", func(v *s3test.Version) { v.Header = http.Header{"X-Amz-Meta-Mtime": {"1600000000.5"}} })
	}
	write("old\n")
	if err := runtime.UseSoon(t.Context(), at.id, func(ctx context.Context, b *rcl.Backend) error {
		o, _, err := b.Find(ctx, "file")
		if err == nil && o.ModTime(ctx).Unix() != 1_600_000_000 {
			t.Errorf("the object does not keep the time of the file: %v", o.ModTime(ctx))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seen := look(t, files, at.at("file"))
	s, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	write("NEW\n")
	for name, seen := range map[string]wire.Entry{"what the list has said": seen, "what the first open has said": now} {
		if _, _, err := files.Open(t.Context(), at.at("file"), seen, volume.FirstPart); wire.CodeOf(err) != wire.CodeChanged {
			t.Errorf("%s: got error %v", name, err)
		}
	}
}

// Without a time, a program that compares size and time takes every file for the one that it knows. So a list shows what it has, although
// it is not the time of the file, and it asks nobody for that. A transfer still learns that it does not know the time.
func TestTimesOfLists(t *testing.T) {
	t.Parallel()
	begin := time.Now().Add(-10 * time.Second)
	var asked atomic.Int32
	counts := func(command, _ string) string {
		if command == "MDTM" || command == "SIZE" {
			asked.Add(1)
		}
		return ""
	}
	store, server := objectStore(t, nil)
	store.write("file", "text")
	lens := func(at *target) string {
		return connect(t, "crypt", "", map[string]string{"remote": at.id + ":" + s3test.Bucket, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none"})
	}
	throughRclone(t, lens(store)).write("secret", "text")
	bucket := s3Bucket(t, nil, func(_ string, next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			asked.Add(1)
		}
		next.ServeHTTP(w, r)
	})
	bucket.write("file", "text")
	asked.Store(0)
	simple, vsftpd := ftpServer(t, ftpConfig{hasSizes: true, hasMinutes: true, before: counts}), realFTP(t, "vsftpd", "")
	at := time.Now().Add(-100 * 24 * time.Hour).UTC().Truncate(time.Minute).Add(59 * time.Second)
	old := time.Now().Add(-400 * 24 * time.Hour).UTC()
	for _, to := range []*target{simple, vsftpd} {
		to.write("file", "text")
		to.write("old", "text")
		if err := errors.Join(os.Chtimes(filepath.Join(to.root, "file"), at, at), os.Chtimes(filepath.Join(to.root, "old"), old, old)); err != nil {
			t.Fatal(err)
		}
	}
	minute, files := at.Truncate(time.Minute), patient()
	for name, test := range map[string]struct {
		at   wire.Location
		want time.Time // or zero for the moment
	}{
		"s3":             {store.at("file"), server.Versions()["file"][0].Time},
		"s3 of rclone":   {bucket.at("file"), time.Time{}},
		"crypt over s3":  {wire.Location{Connection: lens(store), Path: "secret"}, server.Versions()["secret"][0].Time},
		"ftp":            {simple.at("file"), minute},
		"vsftpd":         {vsftpd.at("file"), minute},
		"vsftpd, old":    {vsftpd.at("old"), old.Truncate(24 * time.Hour)},
		"alias over ftp": {wire.Location{Connection: connect(t, "alias", "", map[string]string{"remote": simple.id + ":"}), Path: "file"}, minute},
	} {
		list, err := files.List(t.Context(), wire.Location{Connection: test.at.Connection})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list.Entries, func(e wire.Entry) bool { return e.Path == test.at.Path })
		if i < 0 || list.Entries[i].MTime != nil || list.Entries[i].Listed == nil {
			t.Errorf("%s: got %+v", name, list.Entries)
			continue
		}
		listed := *list.Entries[i].Listed
		if !test.want.IsZero() && !listed.Equal(test.want) || test.want.IsZero() && (listed.Before(begin) || listed.After(time.Now())) {
			t.Errorf("%s: the list says %v, want %v", name, listed, test.want)
		}
		if n := asked.Swap(0); n != 0 {
			t.Errorf("%s: the server was asked %d times for a single file", name, n)
		}
		// The first open takes it for the same file, so nobody is asked twice for each.
		if got, err := readAll(openAt(t, files, test.at, shown(list.Entries[i]), 0)); err != nil || got != "text" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
		asked.Store(0)
	}
}

// The minute of a list stands for all the times in it, but the time that an open has found out only for itself, also if it has no seconds.
func TestMinuteOfAList(t *testing.T) {
	t.Parallel()
	const old, other = "old text", "new text"
	minute := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Minute)
	for name, zone := range map[string]time.Duration{"in UTC": 0, "in the west": -5 * time.Hour, "in the east": 5*time.Hour + 30*time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to, files := ftpServer(t, ftpConfig{hasSizes: true, hasMinutes: true, zone: zone}), patient()
			write := func(content string, at time.Time) {
				t.Helper()
				to.write("file", content)
				if err := os.Chtimes(filepath.Join(to.root, "file"), at, at); err != nil {
					t.Fatal(err)
				}
			}
			write(old, minute)
			line := look(t, files, to.at("file"))
			if want := minute.Add(zone); line.MTime == nil || !line.MTime.Equal(want) {
				t.Fatalf("the list says %v, want %v", line.MTime, want)
			}
			_, now, err := files.Open(t.Context(), to.at("file"), line, 0)
			if zone != 0 {
				// Nobody knows the zone of a server, and a file from another hour can be another one.
				wantCode(t, err, wire.CodeChanged)
			} else if err != nil {
				t.Fatal(err)
			}
			if now.MTime == nil || !now.MTime.Equal(minute) {
				t.Errorf("the server says %+v", now)
			}
			_ = openAt(t, files, to.at("file"), now, 0).Close()
			_ = openAt(t, files, to.at("file"), shown(wire.Entry{Name: now.Name, Path: now.Path, Kind: now.Kind, Size: now.Size, MTime: now.MTime}), 0).Close()
			write(other, minute.Add(30*time.Second))
			_, _, err = files.Open(t.Context(), to.at("file"), now, 0)
			wantCode(t, err, wire.CodeChanged)
			write(other, minute.Add(time.Hour))
			_, _, err = files.Open(t.Context(), to.at("file"), line, 0)
			wantCode(t, err, wire.CodeChanged)
		})
	}
}

// Somebody writes into a log all the time, so it is longer at every look. A program is told one size, and gets the log up to there.
func TestLogThatGrows(t *testing.T) {
	t.Parallel()
	for name, size := range map[string]int{"small": 80, "large": 3*volume.FirstPart + 8} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			log, err := os.Create(filepath.Join(root, "log"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = log.Close() }) // after the end of the server
			lines, grows := 0, atomic.Bool{}
			var mu sync.Mutex
			write := func(count int) {
				mu.Lock()
				defer mu.Unlock()
				for range count {
					if _, err := fmt.Fprintf(log, "%07x\n", lines); err != nil {
						t.Error(err)
					}
					lines++
				}
				// Each change has a time of its own, although the server knows only seconds.
				at := time.Unix(int64(1_700_000_000+lines), 0)
				if err := os.Chtimes(log.Name(), at, at); err != nil {
					t.Error(err)
				}
			}
			write(size / 8)
			at := trusted(t, testssh.Config{Dir: root, Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
				if grows.Load() {
					write(1)
				}
				return testssh.Fate{}
			}})
			files := patient()
			seen := look(t, files, at.at("log"))
			grows.Store(true)
			for range 5 {
				_, now, err := files.Open(t.Context(), at.at("log"), seen, 0)
				wantCode(t, err, wire.CodeChanged) // nobody can tell that from another file, see below
				got, err := readAll(openAt(t, files, at.at("log"), now, 0))
				if err != nil || got != numbered(int(*now.Size)) {
					t.Errorf("got %d of %d bytes, %v", len(got), *now.Size, err)
				}
				// A new list can come between the two.
				_, _, err = files.Open(t.Context(), at.at("log"), now, 0)
				wantCode(t, err, wire.CodeChanged)
				line := look(t, files, at.at("log"))
				if got, err := readAll(openAt(t, files, at.at("log"), line, 0)); err != nil || got != numbered(int(*line.Size)) {
					t.Errorf("after a new list: got %d of %d bytes, %v", len(got), *line.Size, err)
				}
			}
		})
	}
}

// A longer file can also be another one, of which a program must not get the beginning alone. Nor may the end of one that is written anew
// follow on the beginning of the old one.
func TestLongerFileThatIsNoLog(t *testing.T) {
	t.Parallel()
	const size = 2 * volume.FirstPart
	old, other := strings.Repeat("old\n", size/4), strings.Repeat("NEW\n", size/4)+"more"
	at, files := openSSH(t, nil), patient()
	write := func(content string, second int64) {
		t.Helper()
		at.write("new", content)
		if err := os.Chtimes(filepath.Join(at.root, "new"), time.Time{}, time.Unix(1_700_000_000+second, 0)); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(content string, second int64) {
		t.Helper()
		write(content, second)
		if err := os.Rename(filepath.Join(at.root, "new"), filepath.Join(at.root, "file")); err != nil {
			t.Fatal(err)
		}
	}
	replace(old[:100], 0)
	seen := look(t, files, at.at("file"))
	replace(old, 1)
	_, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
	wantCode(t, err, wire.CodeChanged)
	replace(other, 2) // before the second look: whoever comes then gets the file that it was told about
	if got, err := readAll(openAt(t, files, at.at("file"), now, 0)); err != nil || got != old {
		t.Errorf("got %d bytes that begin with %q, %v", len(got), got[:min(4, len(got))], err)
	}
	_, _, err = files.Open(t.Context(), at.at("file"), now, 0)
	wantCode(t, err, wire.CodeChanged)
	replace(other+"and more", 3) // before a new list, which shows this one
	if got, err := readAll(openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)); err != nil || got != other+"and more" {
		t.Errorf("after a new list: got %d bytes that begin with %q, %v", len(got), got[:min(4, len(got))], err)
	}

	replace(old, 4)
	s := openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)
	if err := os.WriteFile(filepath.Join(at.root, "file"), []byte(other), 0o600); err != nil { // in its place
		t.Fatal(err)
	}
	got, err := readAll(s)
	wantCode(t, err, wire.CodeChanged)
	if got != old[:volume.FirstPart] {
		t.Errorf("got %d bytes", len(got))
	}

	replace("", 5)
	seen = look(t, files, at.at("file"))
	replace(old, 6)
	_, _, err = files.Open(t.Context(), at.at("file"), seen, 0)
	wantCode(t, err, wire.CodeChanged)
}

// onlyWhereOpenFilesCanGo skips a test on Windows: its server is on this computer, where nobody can replace or delete a file that is open.
func onlyWhereOpenFilesCanGo(t *testing.T) {
	t.Helper()
	if system.GOOS == "windows" {
		t.Skip("nobody can replace or delete a file here that is open")
	}
}

// Many servers look for the name once more when they are asked about an open file, such as all that are made with this package sftp. If somebody has just
// replaced it, they describe the new file, and the open one is still the old one. Nobody may get its content for the new one.
func TestFileThatIsReplacedWhileItIsOpened(t *testing.T) {
	onlyWhereOpenFilesCanGo(t)
	t.Parallel()
	for _, before := range []int{100, 2*volume.FirstPart + 5} {
		for name, after := range map[string]int{"longer": before + 7, "much longer": before + 3*volume.FirstPart, "shorter": before - 7, "same size": before, "empty": 0} {
			t.Run(fmt.Sprint(before, " ", name), func(t *testing.T) {
				t.Parallel()
				root, files := t.TempDir(), patient()
				put := func(word string, size int, second int64) string {
					content, from := strings.Repeat(word, size)[:size], filepath.Join(root, "new")
					at := time.Unix(1_700_000_000+second, 0)
					if err := errors.Join(os.WriteFile(from, []byte(content), 0o600), os.Chtimes(from, at, at), os.Rename(from, filepath.Join(root, "file"))); err != nil {
						t.Error(err)
					}
					return content
				}
				put("old ", before, 0)
				var isOpen atomic.Bool
				var content atomic.Value
				at := trusted(t, testssh.Config{Dir: root, Links: testssh.Honest,
					OnStat: func(path string) {
						if filepath.Base(path) == "file" && isOpen.CompareAndSwap(true, false) {
							content.Store(put("NEW ", after, 1))
						}
					}})
				seen := look(t, files, at.at("file"))
				isOpen.Store(true)
				_, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
				wantCode(t, err, wire.CodeChanged)
				if isOpen.Load() || *now.Size != int64(after) {
					t.Fatalf("nobody has replaced it in time: %+v", now)
				}
				if got, err := readAll(openAt(t, files, at.at("file"), now, 0)); err != nil || got != content.Load() {
					t.Errorf("got %d of %d bytes that begin with %q, %v", len(got), after, got[:min(4, len(got))], err)
				}

				// The same while the open file is kept for the next one, who has a newer list by then.
				seen = look(t, files, at.at("file"))
				put("2nd ", before+2, 2)
				_, _, err = files.Open(t.Context(), at.at("file"), seen, 0)
				wantCode(t, err, wire.CodeChanged)
				last := put("3rd ", after+4, 3)
				if got, err := readAll(openAt(t, files, at.at("file"), look(t, files, at.at("file")), 0)); err != nil || got != last {
					t.Errorf("after a new list: got %d of %d bytes that begin with %q, %v", len(got), len(last), got[:min(4, len(got))], err)
				}
			})
		}
	}
}

// The same if it is replaced twice in that moment. The second answer about the open file is about the third one then, which seems to be the second one with
// something added.
func TestFileThatIsReplacedTwiceWhileItIsOpened(t *testing.T) {
	onlyWhereOpenFilesCanGo(t)
	t.Parallel()
	for _, sizes := range [][3]int{{500, 1, 700}, {500, 1, 300}, {500, 1, 500}, {200_000, 1, 300_000}, {200_000, 1, 100_000}, {500, 0, 700}, {30_000, 10_000, 20_000}} {
		t.Run(fmt.Sprint(sizes), func(t *testing.T) {
			t.Parallel()
			root, files := t.TempDir(), patient()
			var contents [3]string
			put := func(i int) {
				contents[i] = strings.Repeat([]string{"old ", "NEW ", "3rd "}[i], sizes[i])[:sizes[i]]
				from, at := filepath.Join(root, "new"), time.Unix(1_700_000_000+int64(i), 0)
				if err := errors.Join(os.WriteFile(from, []byte(contents[i]), 0o600), os.Chtimes(from, at, at), os.Rename(from, filepath.Join(root, "file"))); err != nil {
					t.Error(err)
				}
			}
			put(0)
			var looks atomic.Int32
			looks.Store(-1000)
			at := trusted(t, testssh.Config{Dir: root, Links: testssh.Honest, OnStat: func(path string) {
				if i := int(looks.Add(1)); filepath.Base(path) == "file" && (i == 1 || i == 2) {
					put(i)
				}
			}})
			seen := look(t, files, at.at("file"))
			looks.Store(0)
			_, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
			wantCode(t, err, wire.CodeChanged)
			if looks.Load() < 2 {
				put(2)
			}
			for i := range 3 {
				s, next, err := files.Open(t.Context(), at.at("file"), now, 0)
				if err != nil {
					wantCode(t, err, wire.CodeChanged)
					now = next
					continue
				}
				if got, err := readAll(s); err != nil || got != contents[1] && got != contents[2] || len(got) != int(*now.Size) {
					t.Errorf("try %d: got %d bytes that begin with %q, %v", i, len(got), got[:min(4, len(got))], err)
				}
				return
			}
			t.Error("nobody can open it")
		})
	}
}

// A program saves a file by deleting it first, and the name is back a moment later. Whoever opens it in between hears that it is gone, or another one.
func TestFileThatIsAwayForAMoment(t *testing.T) {
	onlyWhereOpenFilesCanGo(t)
	t.Parallel()
	for _, size := range []int{100, 2 * volume.FirstPart} {
		for away := 1; away <= 5; away++ { // looks at the file
			for back := away + 1; back <= away+3; back++ {
				t.Run(fmt.Sprintf("%d away at %d and back at %d", size, away, back), func(t *testing.T) {
					t.Parallel()
					root, files := t.TempDir(), patient()
					put := func(size int) {
						if err := os.WriteFile(filepath.Join(root, "file"), []byte(numbered(size)), 0o600); err != nil {
							t.Error(err)
						}
					}
					put(size)
					var looks atomic.Int32
					looks.Store(-1000)
					at := trusted(t, testssh.Config{Dir: root, Links: testssh.Honest, OnStat: func(path string) {
						if filepath.Base(path) != "file" {
							return
						}
						switch int(looks.Add(1)) {
						case away:
							if err := os.Remove(filepath.Join(root, "file")); err != nil {
								t.Error(err)
							}
						case back:
							put(50)
						}
					}})
					seen := look(t, files, at.at("file"))
					looks.Store(0)
					s, _, err := files.Open(t.Context(), at.at("file"), seen, 0)
					got := ""
					if err == nil {
						got, err = readAll(s)
					}
					if err == nil && got != numbered(size) || err != nil && wire.CodeOf(err) != wire.CodeChanged && wire.CodeOf(err) != wire.CodePathNotFound {
						t.Errorf("got %d bytes, %v", len(got), err)
					}
				})
			}
		}
	}
}

// A file stays open for a moment after somebody has heard that it has changed. Nobody has to come for it, and whoever comes can go again.
func TestFileThatIsHeld(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	content := numbered(3 * volume.FirstPart)
	at.write("file", content[:10])
	files := patient()
	changes := func(files *Files) wire.Entry {
		t.Helper()
		seen := look(t, files, at.at("file"))
		seen.Size = new(int64(1))
		_, now, err := files.Open(t.Context(), at.at("file"), seen, 0)
		wantCode(t, err, wire.CodeChanged)
		return now
	}
	isEmpty := func(files *Files) bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return len(files.held) == 0
	}
	isIdle := func() bool { return isEmpty(files) }
	at.write("file", content)
	changes(files)
	if isIdle() {
		t.Fatal("nothing is held")
	}
	changes(files) // the same version, which one call holds already
	eventually(t, "nobody has come", isIdle)

	for name, leave := range map[string]func(s volume.Stream){"Close": func(s volume.Stream) { _ = s.Close() }, "Rest": volume.Stream.Rest} {
		now := changes(files)
		s := openAt(t, files, at.at("file"), now, 7)
		if got := make([]byte, 10); !isIdle() {
			t.Errorf("%s: another call has come", name)
		} else if _, err := io.ReadFull(s, got); err != nil || string(got) != content[7:17] {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
		leave(s)
		awaits(t, name+" ends the stream", s.Rests())
	}

	// After a change of the connection, it can be the file of another server.
	slow := patient()
	slow.holdsFor = 8 * time.Second // a slow computer needs more than the usual time for the new connection and all of the content
	now := changes(slow)
	runtime.Invalidate(at.id)
	if got, err := readAll(openAt(t, slow, at.at("file"), now, 0)); err != nil || got != content || isEmpty(slow) {
		t.Errorf("a changed connection: got %d bytes, %v; nobody waits any more: %v", len(got), err, isEmpty(slow))
	}
	eventually(t, "nobody has come after the change", func() bool { return isEmpty(slow) })

	// A server that is silent then ends the wait of the second one too.
	now = changes(files)
	server.Freeze()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := files.Open(ctx, at.at("file"), now, 0); err == nil {
		t.Error("a silent server has answered")
	}
	server.Unfreeze()
	eventually(t, "the server is back", func() bool { return at.answers(t, files) })
	if got, err := readAll(openAt(t, files, at.at("file"), now, 0)); err != nil || got != content {
		t.Errorf("at the end: got %d bytes, %v", len(got), err)
	}
}

// Another file gets the name between the look at the file and the request for its content. Even when it has the same size, the
// program must not get the new content with the old time.
func TestFileThatChangesWhileItIsOpened(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]string{"longer": "a longer text", "same size": "b text"} {
		t.Run(name, func(t *testing.T) {
			var hasChanged atomic.Bool
			at := webDAV(t, func(root string, _ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && hasChanged.CompareAndSwap(false, true) {
					if err := os.WriteFile(filepath.Join(root, "file"), []byte(next), 0o600); err != nil {
						t.Error(err)
					}
				}
				return false
			})
			at.write("file", "a text")
			before := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(at.root, "file"), before, before); err != nil {
				t.Fatal(err)
			}
			files := patient()
			_, now, err := files.Open(t.Context(), at.at("file"), look(t, files, at.at("file")), 0)
			wantCode(t, err, wire.CodeChanged)
			if got, err := readAll(openAt(t, files, at.at("file"), now, 0)); err != nil || got != next {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
}

// Whoever reads a file to its end has one version of it, and no part of another one. And a part from the middle is of the version that
// Open has named, because others are read at other times.
func TestReadWhileOthersReplace(t *testing.T) {
	t.Parallel()
	for name, place := range map[string]func(t testing.TB) *target{
		"disk": localDisk, "OpenSSH": func(t testing.TB) *target { return openSSH(t, nil) }, "webdav": func(t testing.TB) *target { return webDAV(t, nil) },
		"smb":    func(t testing.TB) *target { return smbShare(t, "data", nil) },
		"vsftpd": func(t testing.TB) *target { return realFTP(t, "vsftpd", "") }, "proftpd": func(t testing.TB) *target { return realFTP(t, "proftpd", "") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const readers, tries, versions, begin = 3, 100, 6, 1_700_000_000
			at, files := place(t), patient()
			var texts sync.Map
			replace := func(number int) {
				size := []int{10, volume.FirstPart - 1, volume.FirstPart + 1, volume.FirstPart * 3, volume.FirstPart * 3, volume.FirstPart * 5}[rand.IntN(versions)]
				text := strings.Repeat(fmt.Sprintf("%07d\n", number), size/8+1)[:size]
				texts.Store(text, true)
				at.write("new", text)
				// Without a time of their own, two of them could be one version for a server that only knows seconds.
				err := os.Chtimes(filepath.Join(at.root, "new"), time.Time{}, time.Unix(begin+int64(number), 0))
				rename := func() error { return os.Rename(filepath.Join(at.root, "new"), filepath.Join(at.root, "file")) }
				if err = errors.Join(err, rename()); system.GOOS == "windows" { // which refuses it as long as somebody has the old one open
					for end := time.Now().Add(20 * time.Second); err != nil && time.Now().Before(end); err = rename() {
						time.Sleep(time.Millisecond)
					}
				}
				if err != nil {
					t.Error(err)
				}
			}
			replace(0)
			step, done := make(chan bool), make(chan bool)
			go func() {
				defer close(done)
				for number := 1; ; number++ {
					for range rand.IntN(16) { // reads that begin or end meanwhile
						if _, ok := <-step; !ok {
							return
						}
					}
					replace(number)
				}
			}()
			var line sync.WaitGroup
			var whole atomic.Int32
			for range readers {
				line.Go(func() {
					seen := look(t, files, at.at("file"))
					for range tries {
						step <- true
						from := 0
						if *seen.Size > 16 && rand.IntN(2) == 0 {
							from = 8 + 8*rand.IntN(int(*seen.Size/8)-1)
						}
						s, now, err := files.Open(t.Context(), at.at("file"), seen, int64(from))
						if err != nil {
							if now.Size != nil {
								seen = now
							}
							continue
						}
						if from > 0 {
							got := make([]byte, 8)
							if n, err := io.ReadFull(s, got); err == nil && string(got) != fmt.Sprintf("%07d\n", now.MTime.Unix()-begin) {
								t.Errorf("version %d has at %d: %q", now.MTime.Unix()-begin, from, got[:n])
							}
							_ = s.Close()
							continue
						}
						step <- true
						got, err := readAll(s)
						_ = s.Close()
						if _, isVersion := texts.Load(got); err == nil && !isVersion {
							t.Errorf("got %d bytes that are no version of the file: %q ... %q", len(got), got[:min(8, len(got))], got[max(0, len(got)-8):])
						} else if err == nil {
							whole.Add(1)
						}
					}
				})
			}
			line.Wait()
			close(step)
			<-done
			if whole.Load() == 0 {
				t.Error("nobody has read a whole file, so this proves nothing")
			}
		})
	}
}

// A connection that allows only one request at a time can still be read.
func TestReadOverTheOnlyConnection(t *testing.T) {
	t.Parallel()
	ssh := openSSH(t, nil)
	for name, test := range map[string]struct {
		*target
		option string
	}{
		"ftp": {ftpServer(t, ftpConfig{}), "concurrency"}, "ftp with facts": {ftpServer(t, ftpConfig{facts: "proftpd"}), "concurrency"},
		"ftp with sizes": {ftpServer(t, ftpConfig{hasSizes: true}), "concurrency"},
		"vsftpd":         {realFTP(t, "vsftpd", ""), "concurrency"}, "sftp": {ssh, "connections"},
	} {
		t.Run(name, func(t *testing.T) {
			at, files, content := test.target, patient(), numbered(2<<20)
			if err := connections.SetOption(at.id, test.option, "1"); err != nil {
				t.Fatal(err)
			}
			at.write("film", content)
			seen := look(t, files, at.at("film"))
			s := openAt(t, files, at.at("film"), seen, 10)
			if got, err := readAll(s); err != nil || got != content[10:] {
				t.Errorf("got %d bytes, %v", len(got), err)
			}
			// It has changed after the first part, and somebody has to look for that.
			s = openAt(t, files, at.at("film"), seen, 10)
			at.write("film", content+"more")
			got, err := readAll(s)
			if name != "sftp" {
				if wire.CodeOf(err) != wire.CodeChanged || got != content[10:10+volume.FirstPart] {
					t.Errorf("got %d bytes, %v", len(got), err)
				}
				return
			}
			if err != nil || got != content[10:] { // the open file is the same one, and has only become longer
				t.Errorf("got %d bytes, %v", len(got), err)
			}
			// Everybody else can go on there while somebody reads.
			s = openAt(t, files, at.at("film"), look(t, files, at.at("film")), 0)
			if _, err := io.ReadFull(s, make([]byte, volume.FirstPart+1)); err != nil {
				t.Fatal(err)
			}
			look(t, files, at.at("film"))
		})
	}
}

// A folder can have so many files that its list takes longer than the file. And the next stream uses the same connection.
func TestNoFolderIsListedToReadOverFTP(t *testing.T) {
	t.Parallel()
	var lists, logins, parts atomic.Int32
	at := ftpServer(t, ftpConfig{hasSizes: true, before: func(command, _ string) string {
		switch command {
		case "LIST":
			lists.Add(1)
		case "USER":
			logins.Add(1)
		case "RETR":
			parts.Add(1)
		}
		return ""
	}})
	files, content := patient(), numbered(2<<20)
	at.write("song", content)
	at.write("small", "small")
	song, small := look(t, files, at.at("song")), look(t, files, at.at("small"))
	lists.Store(0)
	for i, from := range []int{0, 1 << 20, 5000} {
		s := openAt(t, files, at.at("song"), song, int64(from))
		got := make([]byte, volume.FirstPart/2)
		if _, err := io.ReadFull(s, got); err != nil || string(got) != content[from:from+len(got)] {
			t.Errorf("from %d: %v", from, err)
		}
		if i == 0 {
			if rest, err := readAll(s); err != nil || string(got)+rest != content {
				t.Errorf("the rest: %d bytes, %v", len(rest), err)
			}
		}
		_ = s.Close()
		if got, err := readAll(openAt(t, files, at.at("small"), small, 0)); err != nil || got != "small" {
			t.Errorf("got %q, %v", got, err)
		}
	}
	if lists.Load() != 0 || parts.Load() != 8 { // one of them proves that the server begins where it is told to
		t.Errorf("%d lists, and content was sent %d times", lists.Load(), parts.Load())
	}
	// A stream can begin before the one before it has given its connection back, but no part costs one.
	if n := logins.Load(); n > 3 {
		t.Errorf("%d logins", n)
	}
}

// The server ignores where it shall begin, and says that it does not. Or it knows no way to begin there. Its files can be read all the same,
// and never does a program get the start in place of another part.
func TestFTPServerThatIgnoresTheBeginning(t *testing.T) {
	t.Parallel()
	content := numbered(volume.FirstPart*2 + volume.MostStored)
	for name, config := range map[string]ftpConfig{"without sizes": {}, "with sizes": {hasSizes: true}, "with facts": {facts: "proftpd"}} {
		for says, answer := range map[string]string{"yes": "350 from there", "no": "502 unknown"} {
			t.Run(name+", and says "+says, func(t *testing.T) {
				t.Parallel()
				config := config
				config.before = func(command, _ string) string {
					if command == "REST" {
						return answer
					}
					return ""
				}
				at := ftpServer(t, config)
				at.write("file", content)
				alias := connect(t, "alias", "", map[string]string{"remote": at.id + ":"})
				crypt := connect(t, "crypt", "", map[string]string{"remote": at.id + ":", "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none"})
				throughRclone(t, crypt).write("secret", content)
				for _, at := range []wire.Location{at.at("file"), {Connection: alias, Path: "file"}, {Connection: crypt, Path: "secret"}} {
					files := patient()
					seen := look(t, files, at)
					for _, from := range []int{0, 1, 5000, volume.FirstPart, len(content) - volume.FirstPart - 1, len(content) - 5} {
						if got, err := readAll(openAt(t, files, at, seen, int64(from))); err != nil || got != content[from:] {
							t.Errorf("from %d: %d bytes, right: %v, %v", from, len(got), strings.HasPrefix(content[from:], got), err)
						}
					}
				}
			})
		}
	}
}

// Before the first jump, the server has to prove that it begins where it is told to. A file that becomes longer at that moment is no
// reason to read all others from their start.
func TestFTPServerProvesOnceThatItJumps(t *testing.T) {
	t.Parallel()
	content := numbered(3 * volume.FirstPart)
	for name, config := range map[string]ftpConfig{"without sizes": {}, "with sizes": {hasSizes: true}, "with facts": {facts: "pure-ftpd"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var parts, begun atomic.Int32
			var grows atomic.Pointer[func()]
			config := config
			config.before = func(command, _ string) string {
				switch command {
				case "REST":
					begun.Add(1)
				case "RETR":
					parts.Add(1)
					if grow := grows.Swap(nil); grow != nil {
						(*grow)()
					}
				}
				return ""
			}
			at := ftpServer(t, config)
			at.write("file", content)
			files := patient()
			seen := look(t, files, at.at("file"))
			grow := func() { at.write("file", content+"more") }
			grows.Store(&grow)
			_, _, err := files.Open(t.Context(), at.at("file"), seen, 100)
			wantCode(t, err, wire.CodeChanged)
			seen = look(t, files, at.at("file"))
			parts.Store(0)
			begun.Store(0)
			for range 3 {
				s := openAt(t, files, at.at("file"), seen, volume.FirstPart)
				got := make([]byte, 100)
				if _, err := io.ReadFull(s, got); err != nil || string(got) != content[volume.FirstPart:volume.FirstPart+100] {
					t.Errorf("got %q, %v", got, err)
				}
				_ = s.Close()
			}
			if parts.Load() != 4 || begun.Load() != 4 {
				t.Errorf("the server was asked for %d parts, %d of them not from the start; want one more than the three", parts.Load(), begun.Load())
			}
		})
	}
}

// Lists of facts have exact times. So one at midnight is not that of a file from later on the same day, as it can be in a list for people.
func TestFileFromMidnightOverFTP(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"proftpd", "pure-ftpd"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			at, files := ftpServer(t, ftpKinds[kind]), patient()
			write := func(content string, hour int) {
				at.write("song", content)
				then := time.Date(2025, 6, 7, hour, 0, 0, 0, time.UTC)
				if err := os.Chtimes(filepath.Join(at.root, "song"), then, then); err != nil {
					t.Fatal(err)
				}
			}
			write("old", 0)
			seen := look(t, files, at.at("song"))
			write("new", 5)
			if _, now, err := files.Open(t.Context(), at.at("song"), seen, 0); wire.CodeOf(err) != wire.CodeChanged {
				t.Errorf("got %+v, %v", now, err)
			}
		})
	}
}

// The second answer must not be taken for the one to the next command, or for the rest of the connection each answer is that to the
// question before.
func TestFTPServerThatAnswersTwice(t *testing.T) {
	t.Parallel()
	content := numbered(12 << 20) // more than the system takes from the server while nobody reads
	for name, config := range map[string]ftpConfig{"without sizes": {}, "with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"]} {
		for _, second := range []string{"226 closed", "426 aborted", "550 the client has gone"} {
			t.Run(name+", "+second, func(t *testing.T) {
				t.Parallel()
				config := config
				var lost atomic.Int32
				config.second = second
				config.before = func(command, _ string) string {
					if command == "QUIT" {
						lost.Add(1)
					}
					return ""
				}
				at, files := ftpServer(t, config), patient()
				at.write("film", content)
				seen := look(t, files, at.at("film"))
				for _, from := range []int{0, 5 << 20, 0, 7 << 20} {
					if got, err := readAll(openAt(t, files, at.at("film"), seen, int64(from))); err != nil || got != content[from:] {
						t.Errorf("from %d: %d bytes, %v", from, len(got), err)
					}
					if again := look(t, files, at.at("film")); !again.MTime.Equal(*seen.MTime) || *again.Size != *seen.Size {
						t.Errorf("the list says %+v, and before %+v", again, seen)
					}
				}
				if n := lost.Load(); n != 0 {
					t.Errorf("%d connections were not used again", n)
				}
			})
		}
	}
}

// If an answer fits to nothing, nobody knows to which commands the next ones belong. So nobody waits for one more, and the connection is not
// used again.
func TestFTPServerWithAnAnswerThatFitsToNothing(t *testing.T) {
	t.Parallel()
	content := numbered(12 << 20)
	for name, config := range map[string]ftpConfig{"without sizes": {}, "with sizes": {hasSizes: true}, "with facts": ftpKinds["proftpd"]} {
		for what, answers := range map[string]struct{ second, ready string }{
			"a second one that means nothing": {second: "500 what"}, "ready with 250": {ready: "250 ok"},
			"never ready": {ready: "450 busy"}, "ready is unknown": {ready: "502 unknown"},
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				t.Parallel()
				config := config
				config.second, config.isBroken = answers.second, new(atomic.Bool)
				config.before = func(command, _ string) string {
					if command == "NOOP" {
						return answers.ready
					}
					return ""
				}
				at, files := ftpServer(t, config), patient()
				at.write("film", content)
				seen := look(t, files, at.at("film"))
				for range 2 {
					config.isBroken.Store(false)
					s, _, err := files.Open(t.Context(), at.at("film"), seen, 1<<20)
					if name != "without sizes" && config.isBroken.Load() { // the next question about the file needs the same connection
						if wire.CodeOf(err) != wire.CodeRemoteError {
							t.Errorf("open: %v", err)
						}
					} else if err != nil {
						t.Errorf("open: %v", err)
					} else if got, err := readAll(s); err != nil || got != content[1<<20:] {
						t.Errorf("%d bytes, %v", len(got), err)
					}
					if again := look(t, files, at.at("film")); !again.MTime.Equal(*seen.MTime) || *again.Size != *seen.Size {
						t.Errorf("the list says %+v, and before %+v", again, seen)
					}
				}
			})
		}
	}
}

func TestStreamRests(t *testing.T) {
	t.Parallel()
	at, _ := sftpServer(t, testssh.Config{})
	content := numbered(2 << 20)
	at.write("film", content)
	files := New(runtime)
	seen := look(t, files, at.at("film"))
	read := func(s volume.Stream, size int) string {
		t.Helper()
		got := make([]byte, size)
		if _, err := io.ReadFull(s, got); err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	isResting := func(s volume.Stream) bool {
		select {
		case <-s.Rests():
			return true
		default:
			return false
		}
	}
	wantRest := func(what string, s volume.Stream, begin, atLeast, atMost int) {
		t.Helper()
		got, err := readAll(s)
		if !errors.Is(err, volume.ErrRests) || err != volume.ErrRests || len(got) < atLeast || len(got) > atMost || got != content[begin:begin+len(got)] {
			t.Errorf("%s: a stream that rests has %d bytes, and then %v", what, len(got), err)
		}
	}

	start := time.Now()
	s := openAt(t, files, at.at("film"), seen, 1000)
	awaits(t, "nobody reads", s.Rests())
	if took := time.Since(start); took < files.restsAfter {
		t.Errorf("it rests after %v", took)
	}
	wantRest("after the first part", s, 1000, volume.FirstPart, volume.FirstPart)

	s = openAt(t, files, at.at("film"), seen, 0)
	if read(s, volume.FirstPart+10) != content[:volume.FirstPart+10] {
		t.Error("wrong bytes")
	}
	awaits(t, "nobody reads any more", s.Rests())
	wantRest("in the middle", s, volume.FirstPart+10, volume.MostStored, volume.MostStored)

	s = openAt(t, files, at.at("film"), seen, 0)
	read(s, volume.FirstPart+10)
	s.Rest()
	if !isResting(s) {
		t.Error("it does not rest")
	}
	wantRest("because it has to", s, volume.FirstPart+10, 0, volume.MostStored)

	s = openAt(t, files, at.at("film"), seen, 0)
	_ = s.Close()
	if !isResting(s) {
		t.Error("it is closed and does not rest")
	}
}

// A program can take its time, as a music player does. For that the server has no limit.
func TestStreamForASlowReader(t *testing.T) {
	t.Parallel()
	at, _ := sftpServer(t, testssh.Config{})
	content := numbered(3 * volume.FirstPart)
	at.write("song", content)
	files := patient()
	files.restsAfter = 10 * time.Second
	s := openAt(t, files, at.at("song"), look(t, files, at.at("song")), 0)
	got := make([]byte, 0, len(content))
	for start := time.Now(); time.Since(start) < silentFor+5*time.Second; time.Sleep(files.restsAfter / 20) {
		one := make([]byte, 1)
		if _, err := s.Read(one); err != nil {
			t.Fatalf("after %v: %v", time.Since(start), err)
		}
		got = append(got, one...)
	}
	if rest, err := readAll(s); err != nil || string(got)+rest != content {
		t.Errorf("got %d bytes, %v", len(got)+len(rest), err)
	}
}

// Wherever the connection breaks, a program gets the right bytes and then an error, and the next one gets the file.
func TestConnectionBreaksAtEveryRequest(t *testing.T) {
	t.Parallel()
	content := numbered(3 * volume.FirstPart)
	for name, fate := range map[string]testssh.Fate{"before": {Lost: true}, "after": {Mute: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var left atomic.Int64 // requests until the break, if it is not negative
			left.Store(-1)
			at := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func([]byte) testssh.Fate {
				if left.Load() >= 0 && left.Add(-1) < 0 {
					return fate
				}
				return testssh.Fate{}
			}})
			at.write("file", content)
			files := patient()
			seen, whole := look(t, files, at.at("file")), 0
			for request := int64(0); whole < 3; request++ { // until the file needs fewer requests than that
				left.Store(request)
				got, isBroken := "", false
				s, _, err := files.Open(t.Context(), at.at("file"), seen, 0)
				if err == nil {
					got, err = readAll(s)
					_ = s.Close()
				}
				isBroken = left.Swap(-1) < 0
				switch code := wire.CodeOf(err); {
				case got != content[:len(got)] || err == nil && len(got) != len(content):
					t.Errorf("request %d: got %d bytes, and not those of the file, and %v", request, len(got), err)
				case err != nil && code != wire.CodeRemoteUnreachable && code != wire.CodeRemoteError:
					t.Errorf("request %d: got error %v", request, err)
				case err == nil && !isBroken:
					whole++
				}
				if got, err := readAll(openAt(t, files, at.at("file"), seen, 0)); err != nil || got != content {
					t.Errorf("after request %d: got %d bytes, %v", request, len(got), err)
				}
			}
		})
	}
}

// A server sends less than it was asked for if the option chunk_size is more than it knows. The library takes that for the end of the file, or
// leaves out what is missing. No packet has room for more than 255 KiB of a file, so nobody asks for more.
func TestServerThatSendsLessThanItWasAskedFor(t *testing.T) {
	t.Parallel()
	const largest = 255 << 10
	sends := func(most int) func(t *testing.T) *target {
		return func(t *testing.T) *target {
			return trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				const read = 5
				if asked := binary.BigEndian.Uint32(packet[len(packet)-4:]); packet[4] == read && asked > largest {
					t.Errorf("the server was asked for %d bytes at once", asked)
				}
				return testssh.Fate{}
			}, OnAnswer: func(_ byte, packet []byte) []byte {
				const data, before = 103, 4 + 1 + 4 + 4 // the length of all, the kind, the number of the request, the length of the content
				if packet[4] != data || len(packet) <= before+most {
					return packet
				}
				binary.BigEndian.PutUint32(packet, uint32(before+most-4))
				binary.BigEndian.PutUint32(packet[9:], uint32(most))
				return packet[:before+most]
			}})
		}
	}
	for name, place := range map[string]func(t *testing.T) *target{
		"library": func(t *testing.T) *target { at, _ := sftpServer(t, testssh.Config{}); return at },
		"OpenSSH": sends(largest), "64 KiB": sends(64 << 10), "20,000 bytes": sends(20_000),
	} {
		for _, chunk := range []int{16, 32, 64, 255, 256, 1024} {
			t.Run(fmt.Sprintf("%s, asked for %d KiB", name, chunk), func(t *testing.T) {
				t.Parallel()
				at := place(t)
				if err := connections.SetOption(at.id, "chunk_size", fmt.Sprintf("%dKi", chunk)); err != nil {
					t.Fatal(err)
				}
				c, err := connections.Connection(at.id)
				if err != nil {
					t.Fatal(err)
				}
				lens := connect(t, "chunker", "", map[string]string{"remote": at.id + ":" + c.Root, "chunk_size": "1Gi"})
				files := patient()
				for name, size := range map[string]int{
					"long": 3<<20 - 5,
					// After the first part, the server is asked for all of the rest at once, and the end of the file comes right after a short answer.
					"short": volume.FirstPart + min(chunk<<10, largest),
				} {
					content := numbered(size)
					at.write(name, content)
					for _, place := range []wire.Location{at.at(name), {Connection: lens, Path: name}} { // the two ways to open a file
						seen := look(t, files, place)
						for _, from := range []int{0, 300_001, size - 5} {
							if from > size {
								continue
							}
							if got, err := readAll(openAt(t, files, place, seen, int64(from))); err != nil || got != content[from:] {
								t.Errorf("%s from %d: %d of %d bytes, right: %v, %v", name, from, len(got), size-from, got == content[from:], err)
							}
						}
					}
				}
			})
		}
	}
}

// A lens opens a file anew for each part of it. If it asked the server for more than the part, a slow line would be busy with that for longer
// than anybody waits.
func TestLensAsksForNothingBehindItsPart(t *testing.T) {
	t.Parallel()
	content := numbered(8 << 20)
	for _, chunk := range []string{"32Ki", "255Ki"} {
		t.Run(chunk, func(t *testing.T) {
			t.Parallel()
			var behind atomic.Int64
			at := trusted(t, testssh.Config{Dir: t.TempDir(), Program: testssh.OpenSSH(t), OnRequest: func(packet []byte) testssh.Fate {
				const read = 5
				if packet[4] == read {
					from, size := binary.BigEndian.Uint64(packet[len(packet)-12:]), binary.BigEndian.Uint32(packet[len(packet)-4:])
					behind.Store(max(behind.Load(), int64(from)+int64(size)))
				}
				return testssh.Fate{}
			}})
			at.write("film", content)
			if err := connections.SetOption(at.id, "chunk_size", chunk); err != nil {
				t.Fatal(err)
			}
			c, err := connections.Connection(at.id)
			if err != nil {
				t.Fatal(err)
			}
			place := wire.Location{Connection: connect(t, "chunker", "", map[string]string{"remote": at.id + ":" + c.Root, "chunk_size": "1Gi"}), Path: "film"}
			files := patient()
			seen := look(t, files, place)
			for _, from := range []int64{0, 3 << 20} {
				s, begin := openAt(t, files, place, seen, from), make([]byte, 10)
				if _, err := io.ReadFull(s, begin); err != nil || string(begin) != content[from:from+10] {
					t.Errorf("from %d: %q, %v", from, begin, err)
				}
				if end := behind.Load(); end != from+volume.FirstPart {
					t.Errorf("from %d: the server was asked for the file until %d", from, end)
				}
			}
		})
	}
}

// relay stands between a client and a server, and can end all connections at once, as a server that is started again.
type relay struct {
	mu    sync.Mutex
	open  []net.Conn
	holds bool     // keep back that an FTP server has sent all that is behind the first part of a file
	late  []func() // send that after all, and end the connection
	// sees gets every command before the server does, and "" for a new connection.
	sees func(command string)
}

func (r *relay) tell(command string) {
	r.mu.Lock()
	sees := r.sees
	r.mu.Unlock()
	if sees != nil {
		sees(command)
	}
}

// startRelay changes a connection so that it leads through a relay.
func startRelay(t testing.TB, id string) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testssh.CloseForGood(listener) })
	c, err := connections.Connection(id)
	if err != nil {
		t.Fatal(err)
	}
	server := net.JoinHostPort(c.Options["host"], c.Options["port"])
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	if err := connections.SetOption(id, "port", port); err != nil {
		t.Fatal(err)
	}
	r := &relay{}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			r.tell("")
			to, err := net.Dial("tcp", server)
			if err != nil {
				_ = client.Close()
				continue
			}
			r.mu.Lock()
			r.open = append(r.open, client, to)
			r.mu.Unlock()
			var isRest atomic.Bool // whether the last command but one asks for that
			go r.pass(client, to, func(command []byte) int {
				if !bytes.HasPrefix(command, []byte("RETR ")) {
					isRest.Store(string(command) == fmt.Sprintf("REST %d\r\n", volume.FirstPart))
				}
				r.tell(string(command))
				return len(command)
			})
			go r.pass(to, client, func(answers []byte) int {
				r.mu.Lock()
				defer r.mu.Unlock()
				end := bytes.Index(answers, []byte("226 ")) // can come together with the one before it
				if !r.holds || !isRest.Load() || end < 0 {
					return len(answers)
				}
				r.open = slices.DeleteFunc(r.open, func(c net.Conn) bool { return c == client || c == to })
				last := bytes.Clone(answers[end:])
				r.late = append(r.late, func() {
					_, _ = client.Write(last)
					_ = client.Close()
					_ = to.Close()
				})
				return end
			})
		}
	}()
	return r
}

// pass hands on what comes, until less than all of it may pass.
func (r *relay) pass(from, to net.Conn, passes func(p []byte) int) {
	p := make([]byte, 64<<10)
	for {
		n, err := from.Read(p)
		if n > 0 {
			most := passes(p[:n])
			if _, writeErr := to.Write(p[:most]); err == nil {
				err = writeErr
			}
			if most < n {
				return
			}
		}
		if err != nil {
			_ = to.Close()
			return
		}
	}
}

// cut ends all connections. The client gets the last words before, if there are any.
func (r *relay) cut(words string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, c := range r.open {
		if i%2 == 0 && words != "" {
			_, _ = io.WriteString(c, words)
		}
		_ = c.Close()
	}
	r.open = nil
}

// After a restart of a server, or if it ends what nobody has used for a while, the connections that rclone keeps are dead. Whoever comes first
// does not hear of it.
func TestReadAfterARestart(t *testing.T) {
	t.Parallel()
	content := numbered(volume.FirstPart + volume.MostStored + 1<<20) // so that a stream that nobody reads keeps its connection
	behind := func(place func(t *testing.T) *target) func(t *testing.T) (*target, func(words string)) {
		return func(t *testing.T) (*target, func(words string)) {
			at := place(t)
			return at, startRelay(t, at.id).cut
		}
	}
	for name, place := range map[string]func(t *testing.T) (*target, func(words string)){
		"sftp": func(t *testing.T) (*target, func(words string)) {
			at, server := sftpServer(t, testssh.Config{})
			return at, func(string) { server.DropConnections() }
		},
		"smb":            behind(func(t *testing.T) *target { return smbShare(t, "data", nil) }),
		"ftp":            behind(func(t *testing.T) *target { return ftpServer(t, ftpConfig{}) }),
		"ftp with sizes": behind(func(t *testing.T) *target { return ftpServer(t, ftpConfig{hasSizes: true}) }),
		"ftp with facts": behind(func(t *testing.T) *target { return ftpServer(t, ftpKinds["proftpd"]) }),
	} {
		for says, words := range map[string]string{"": "", ", which says so": "421 Timeout.\r\n"} {
			if words != "" && !strings.HasPrefix(name, "ftp") {
				continue
			}
			t.Run(name+says, func(t *testing.T) {
				t.Parallel()
				at, cut := place(t)
				at.write("film", content)
				at.write("small", "small")
				files := patient()
				film, small := look(t, files, at.at("film")), look(t, files, at.at("small"))
				for question, ask := range map[string]func() error{
					"open": func() error {
						got, err := readAll(openAt(t, files, at.at("small"), small, 0))
						if err == nil && got != "small" {
							return fmt.Errorf("got %q", got)
						}
						return err
					},
					"look":  func() error { _, err := files.Look(t.Context(), at.at("small")); return err },
					"whole": func() error { _, _, err := files.Whole(t.Context(), at.at("small"), 100); return err },
					"space": func() error { _, err := files.Space(t.Context(), at.at("")); return err },
				} {
					var streams []volume.Stream // each has a connection of its own
					for range 3 {
						streams = append(streams, openAt(t, files, at.at("film"), film, 0))
					}
					for _, s := range streams {
						if _, err := readAll(s); err != nil {
							t.Fatal(err)
						}
					}
					look(t, files, at.at("small")) // gives its connection back before it returns
					cut(words)
					if err := ask(); err != nil {
						t.Errorf("%s: %v", question, err)
					}
				}
			})
		}
	}
}

// A stream gives its connection back as soon as the server has said that the whole file was sent, and that can be the last thing that it says. If
// several of them end while somebody else asks, all that they give back is dead.
func TestReadWhileStreamsEnd(t *testing.T) {
	t.Parallel()
	content := numbered(volume.FirstPart + volume.MostStored + 1<<20)
	for when, command := range map[string]string{"while it opens a connection": "", "while it gets the content": "RETR small\r\n"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			at := ftpServer(t, ftpConfig{})
			server := startRelay(t, at.id)
			at.write("film", content)
			at.write("small", "small")
			files := patient()
			film, small := look(t, files, at.at("film")), look(t, files, at.at("small"))
			server.mu.Lock()
			server.holds = true
			server.mu.Unlock()
			var streams []volume.Stream
			for range 6 { // rclone itself tries three
				streams = append(streams, openAt(t, files, at.at("film"), film, 0))
			}
			for _, s := range streams {
				if _, err := readAll(s); err != nil {
					t.Fatal(err)
				}
			}
			eventually(t, "all streams wait for the last answer", func() bool {
				server.mu.Lock()
				defer server.mu.Unlock()
				return len(server.late) == len(streams)
			})
			var once sync.Once
			server.mu.Lock()
			server.holds, server.sees = false, func(now string) {
				if now == command {
					once.Do(func() {
						for _, end := range server.late {
							end()
						}
						time.Sleep(100 * time.Millisecond) // so that they are back; a slower computer only makes the test easier
					})
				}
			}
			server.mu.Unlock()
			server.cut("")
			if got, err := readAll(openAt(t, files, at.at("small"), small, 0)); err != nil || got != "small" {
				t.Errorf("got %q, %v", got, err)
			}
			once.Do(func() { t.Error("the streams have not ended meanwhile") })
		})
	}
}

// Some servers lock an account after a few wrong passwords.
func TestRefusedPasswordIsSentOnce(t *testing.T) {
	t.Parallel()
	var refuses atomic.Bool
	var refused atomic.Int32
	at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		if refuses.Load() || r.Method == http.MethodGet {
			refuses.Store(true)
			refused.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		return false
	})
	at.write("a", "A")
	files := patient()
	_, _, err := files.Open(t.Context(), at.at("a"), look(t, files, at.at("a")), 0)
	wantCode(t, err, wire.CodeRemoteAuthFailed)
	if n := refused.Load(); n != 1 {
		t.Errorf("the password was refused %d times", n)
	}
}

// answers reports whether the connection works.
func (g *target) answers(t testing.TB, files *Files) bool {
	_, err := files.Folder(t.Context(), g.at(""))
	return err == nil
}

func TestCloseDoesNotWait(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	const soon = silentFor / 2 // whoever waits for the server waits for all of it, and a slow computer needs some time too
	server.Mkdir("/dead")
	at.write("dead/film", numbered(1<<20))
	at.write("a", "A")
	files := patient()
	seen := look(t, files, at.at("dead/film"))
	s := openAt(t, files, at.at("dead/film"), seen, 0)
	if _, err := io.ReadFull(s, make([]byte, volume.FirstPart)); err != nil {
		t.Fatal(err)
	}
	server.FreezeFolder("/dead")
	result := make(chan error, 1)
	go func() {
		_, err := s.Read(make([]byte, 1))
		result <- err
	}()
	eventually(t, "the stream waits", func() bool { return server.Held() > 0 })
	start := time.Now()
	_ = s.Close()
	if err := <-result; err == nil || time.Since(start) > soon {
		t.Errorf("Read has ended after %v with %v", time.Since(start), err)
	}
	// The rest of the server still answers, on a connection that no stream has.
	if got, err := readAll(openAt(t, files, at.at("a"), look(t, files, at.at("a")), 0)); err != nil || got != "A" {
		t.Errorf("got %q, %v", got, err)
	}
	// An Open whose caller has gone.
	ctx, cancel := context.WithCancel(t.Context())
	opened := make(chan error, 1)
	held := server.Held()
	go func() {
		_, _, err := files.Open(ctx, at.at("dead/film"), seen, 0)
		opened <- err
	}()
	eventually(t, "the opening waits", func() bool { return server.Held() > held })
	start = time.Now()
	cancel()
	err := <-opened
	wantCode(t, err, wire.CodeRemoteTimeout)
	if took := time.Since(start); took > soon {
		t.Errorf("Open has ended after %v", took)
	}
	// Nothing of this engine goes on waiting for the dead folder.
	eventually(t, "the connections to the dead folder are cut", func() bool { return server.OpenConnections() <= 1 })
	server.UnfreezeFolder("/dead")
}

func TestFrozenServer(t *testing.T) {
	t.Parallel()
	content := numbered(1 << 20)
	type frozen struct {
		*target
		freeze, thaw func()
	}
	sftp := func(t *testing.T) frozen {
		at, server := sftpServer(t, testssh.Config{})
		return frozen{at, server.Freeze, server.Unfreeze}
	}
	// dav says nothing any more after so many bytes of a file.
	dav := func(after int) func(t *testing.T) frozen {
		return func(t *testing.T) frozen {
			var isFrozen atomic.Bool
			at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
				if !isFrozen.Load() {
					return false
				}
				if r.Method == "PROPFIND" && after > 0 {
					return false
				}
				_, _ = io.Copy(io.Discard, r.Body) // or the server does not notice that the client has gone
				if after > 0 {
					from := 0
					_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
					w.Header().Set("Content-Range", fmt.Sprintf("%s/%d", strings.Replace(r.Header.Get("Range"), "=", " ", 1), len(content)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = io.WriteString(w, content[from:from+after])
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
				return true
			})
			return frozen{at, func() { isFrozen.Store(true) }, func() { isFrozen.Store(false) }}
		}
	}
	for name, test := range map[string]struct {
		start func(t *testing.T) frozen
		begun bool // whether somebody has read the first part before
		gets  int  // what still comes after that
	}{
		"sftp": {sftp, false, 0}, "sftp in the middle": {sftp, true, 0},
		"webdav": {dav(0), false, 0}, "webdav in the first part": {dav(1000), false, 0},
		"webdav in the middle": {dav(0), true, 0}, "webdav in the rest": {dav(1000), true, 1000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := test.start(t)
			at.write("film", content)
			files := patient()
			seen := look(t, files, at.at("film"))
			var err error
			var start time.Time
			if !test.begun {
				at.freeze()
				start = time.Now()
				_, _, err = files.Open(t.Context(), at.at("film"), seen, 0)
			} else {
				s := openAt(t, files, at.at("film"), seen, 0)
				if _, err := io.ReadFull(s, make([]byte, volume.FirstPart)); err != nil {
					t.Fatal(err)
				}
				at.freeze()
				got := make([]byte, test.gets)
				if _, err := io.ReadFull(s, got); err != nil || string(got) != content[volume.FirstPart:volume.FirstPart+test.gets] {
					t.Errorf("before the silence: %d bytes, %v", len(got), err)
				}
				start = time.Now()
				_, err = s.Read(make([]byte, 1))
			}
			wantCode(t, err, wire.CodeRemoteTimeout)
			if took := time.Since(start); took < 25*time.Second || took > 40*time.Second {
				t.Errorf("the error came after %v", took)
			}
			at.thaw()
			eventually(t, "the server is back", func() bool { return at.answers(t, files) })
		})
	}
}

// What is said about a list that is not whole gets to the user.
func TestLostSaysNoSecret(t *testing.T) {
	t.Parallel()
	const password = "dav-pass-1"
	at := webDAV(t, func(_ string, w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>`+
			`<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response><d:response><d:href>/a</d:href><d:status>HTTP/1.1 403 not with `+password+`</d:status></d:response>`+
			`<d:response><d:href>/b</d:href><d:propstat><d:prop><d:getcontentlength>1</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
		return true
	})
	if err := errors.Join(connections.SetOption(at.id, "user", "u"), connections.SetOption(at.id, "pass", obscure.MustObscure(password))); err != nil {
		t.Fatal(err)
	}
	list, err := New(runtime).List(t.Context(), at.at(""))
	if err != nil || len(list.Entries) != 1 || !strings.Contains(list.Lost, "403") || strings.Contains(list.Lost, password) {
		t.Errorf("%+v, %v", list, err)
	}
}

func TestWhole(t *testing.T) {
	t.Parallel()
	content, changed := numbered(1<<20), time.Now().Add(-time.Hour)
	var hasSize atomic.Bool
	at := pageWith(t, func() (string, time.Time) { return content, changed }, func(w http.ResponseWriter, r *http.Request) bool {
		if !hasSize.Load() {
			w.Header().Set("Last-Modified", changed.UTC().Format(http.TimeFormat))
			w.(http.Flusher).Flush() // so the answer has no length
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, content)
			}
			return true
		}
		return false
	})
	files := patient()
	seen := look(t, files, at)
	if seen.Size != nil {
		t.Fatalf("the list has a size: %+v", seen)
	}
	got, now, err := files.Whole(t.Context(), at, int64(len(content)))
	if err != nil || string(got) != content || now.Size == nil || *now.Size != int64(len(content)) || now.MTime == nil || !now.MTime.Equal(changed.Truncate(time.Second)) {
		t.Errorf("got %d bytes, %+v, %v", len(got), now, err)
	}
	// While somebody reads it, a hasher learns the hash of the file, which it could not say before.
	below, _ := sftpServer(t, testssh.Config{})
	below.write("file", content)
	hasher := wire.Location{Connection: connect(t, "hasher", "", map[string]string{"remote": below.id + ":/"}), Path: "file"}
	if got, _, err := files.Whole(t.Context(), hasher, int64(len(content))); err != nil || string(got) != content {
		t.Errorf("through a hasher: got %d bytes, %v", len(got), err)
	}
	if _, _, err := files.Whole(t.Context(), at, int64(len(content))-1); err != volume.ErrTooLarge {
		t.Errorf("got error %v, want ErrTooLarge", err)
	}
	// Nobody can read it in parts: no place in it is certain.
	for _, seen := range []wire.Entry{seen, now} {
		_, now, err := files.Open(t.Context(), at, seen, 0)
		wantCode(t, err, wire.CodeChanged)
		if now.Size != nil || now.Kind != wire.File {
			t.Errorf("the server says %+v", now)
		}
	}
	hasSize.Store(true)
	if got, now, err := files.Whole(t.Context(), at, int64(len(content))); err != nil || string(got) != content || *now.Size != int64(len(content)) {
		t.Errorf("got %d bytes, %+v, %v", len(got), now, err)
	}
	_, _, err = files.Whole(t.Context(), wire.Location{Connection: at.Connection, Path: "nothing"}, 10)
	if err == nil {
		t.Error("a file that is not there has content")
	}
}

// A call that nobody waits for any more still keeps its connection. If there are only a few, the volume must not take another one for it, or
// none would be left for the transfers.
func TestRoomBesideCallsThatHang(t *testing.T) {
	t.Parallel()
	at, server := sftpServer(t, testssh.Config{})
	if err := connections.SetOption(at.id, "connections", "4"); err != nil {
		t.Fatal(err)
	}
	server.Mkdir("/dead")
	at.write("dead/film", numbered(1000))
	at.write("a", "A")
	files := patient()
	seen := look(t, files, at.at("dead/film"))
	together := func() int { return files.Room(at.at("dead")).Together }
	if got := together(); got != 3 {
		t.Fatalf("at first: %d", got)
	}
	server.FreezeFolder("/dead")
	for hanging := 1; hanging <= 3; hanging++ {
		ctx, cancel := context.WithCancel(t.Context())
		opened := make(chan error, 1)
		held := server.Held()
		go func() {
			_, _, err := files.Open(ctx, at.at("dead/film"), seen, 0)
			opened <- err
		}()
		eventually(t, "the opening waits", func() bool { return server.Held() > held })
		if got := together(); got != 4-hanging {
			t.Errorf("a call for which somebody waits: %d of 3, with %d that hang", got, hanging-1)
		}
		cancel()
		if err := <-opened; err == nil {
			t.Fatal("the dead folder has answered")
		}
		eventually(t, "the call counts", func() bool { return together() == 3-hanging })
	}
	if got, err := readAll(openAt(t, files, at.at("a"), look(t, files, at.at("a")), 0)); err != nil || got != "A" {
		t.Errorf("with the last connection: got %q, %v", got, err)
	}
	eventually(t, "the connections are cut", func() bool { return together() == 3 })
	server.UnfreezeFolder("/dead")
}

func TestRoom(t *testing.T) {
	t.Parallel()
	room := func(streams, lists int) [2]int { return [2]int{streams, lists} }
	files := patient()
	for _, test := range []struct {
		typ, option, value string
		want               [2]int
	}{
		{"sftp", "", "", room(8, 4)}, {"webdav", "", "", room(8, 4)}, {"ftp", "", "", room(4, 2)},
		{"ftp", "concurrency", "1", room(1, 1)}, {"ftp", "concurrency", "2", room(1, 1)}, {"ftp", "concurrency", "3", room(2, 1)},
		{"ftp", "concurrency", "8", room(4, 2)}, {"ftp", "concurrency", "0", room(4, 2)},
		{"sftp", "connections", "1", room(1, 1)}, {"sftp", "connections", "2", room(1, 1)}, {"sftp", "connections", "3", room(2, 1)},
		{"sftp", "connections", "8", room(7, 1)}, {"sftp", "connections", "20", room(8, 4)},
	} {
		id := connect(t, test.typ, "", map[string]string{test.option: test.value})
		want := volume.Room{Connection: id, Streams: test.want[0], Lists: test.want[1]}
		if most, _ := strconv.Atoi(test.value); most > 0 {
			want.IsLimited, want.Together, want.Most = true, max(1, most-1), most
		}
		if got := files.Room(wire.Location{Connection: id, Path: "a/b"}); got != want {
			t.Errorf("%s with %s=%s: got %+v, want %+v", test.typ, test.option, test.value, got, want)
		}
		lens := connect(t, "crypt", "", map[string]string{"remote": connect(t, "alias", "", map[string]string{"remote": id + ":docs"}) + ":secret"})
		if got := files.Room(wire.Location{Connection: lens, Path: "x"}); got != want {
			t.Errorf("%s with %s=%s behind two lenses: got %+v, want %+v", test.typ, test.option, test.value, got, want)
		}
	}
	ftp, dav := connect(t, "ftp", "", nil), connect(t, "webdav", "", nil)
	both := connect(t, "combine", "", map[string]string{"upstreams": fmt.Sprintf(`one=%s: "two words=%s:docs"`, ftp, dav)})
	for path, want := range map[string]volume.Room{
		"": {Connection: both, Streams: 4, Lists: 2}, "one": {Connection: ftp, Streams: 4, Lists: 2},
		"one/a": {Connection: ftp, Streams: 4, Lists: 2}, "two words/a": {Connection: dav, Streams: 8, Lists: 4},
		"another": {Connection: both, Streams: 4, Lists: 2},
	} {
		if got := files.Room(wire.Location{Connection: both, Path: path}); got != want {
			t.Errorf("%q of a combine: got %+v, want %+v", path, got, want)
		}
	}
	// A connection that is built on another one does not begin at its root.
	rooted := connect(t, "combine", "one", map[string]string{"upstreams": fmt.Sprintf("one=%s: two=%s:", ftp, dav)})
	alias := connect(t, "alias", "", map[string]string{"remote": rooted + ":two"})
	for at, want := range map[wire.Location]string{{Connection: rooted, Path: "a"}: ftp, {Connection: alias, Path: "a"}: dav} {
		if got := files.Room(at); got.Connection != want {
			t.Errorf("%+v: got %+v, want %s", at, got, want)
		}
	}
	union := connect(t, "union", "", map[string]string{"upstreams": dav + ":a:ro " + ftp + ": /on/this/computer:nc"})
	if got, want := files.Room(wire.Location{Connection: union}), (volume.Room{Connection: union, Streams: 4, Lists: 2}); got != want {
		t.Errorf("a union: got %+v, want %+v", got, want)
	}
	few := connect(t, "sftp", "", map[string]string{"connections": "4"})
	union = connect(t, "union", "", map[string]string{"upstreams": dav + ": " + few + ": " + connect(t, "ftp", "", map[string]string{"concurrency": "9"}) + ":"})
	if got, want := files.Room(wire.Location{Connection: union}), (volume.Room{Connection: union, Streams: 3, Lists: 1, IsLimited: true, Together: 3, Most: 4}); got != want {
		t.Errorf("a union with limits: got %+v, want %+v", got, want)
	}
	// Two that lead to each other cannot be opened, but nobody has to wait for ever because of them.
	circle := connect(t, "alias", "", nil)
	if err := connections.SetOption(circle, "remote", connect(t, "alias", "", map[string]string{"remote": circle + ":"})+":"); err != nil {
		t.Fatal(err)
	}
	if got := files.Room(wire.Location{Connection: circle}); got.Streams < 1 || got.Lists < 1 {
		t.Errorf("a circle: got %+v", got)
	}
}
