package transfer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	system "runtime"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"

	"github.com/rclone/rclone/fs/config/obscure"
)

// The queue looks for the marker under the name that it has chosen, and Discard deletes it.
func TestMark(t *testing.T) {
	t.Parallel()
	files := New(runtime)
	server, _ := sftpServer(t, testssh.Config{})
	const name = "fb-marker.partial"
	for kind, to := range map[string]*target{
		"local": localDisk(t), "sftp": server, "webdav": webDAV(t, nil), "ftp": ftpServer(t, ftpConfig{hidesDots: true}),
	} {
		if err := files.MakeFolder(t.Context(), to.at("dir")); err != nil {
			t.Fatal(err)
		}
		to.write("dir/file", "content")
		u := queue.Upload{Item: "marker", Target: to.at("dir/" + name)}
		for range 2 { // the first answer can have been lost
			if err := files.Mark(t.Context(), u); err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			to.wantFile(t, "dir/"+name, markText)
		}
		if e, err := files.Stat(t.Context(), u.Target); err != nil || e.Path != u.Target.Path {
			t.Errorf("%s: %+v, %v", kind, e, err)
		}
		for range 2 {
			if err := files.Discard(t.Context(), u); err != nil {
				t.Errorf("%s: %v", kind, err)
			}
			to.wantNone(t, "dir/"+name)
		}
		to.wantFile(t, "dir/file", "content")

		// It must not make the target folder on the disk below, nor write after everybody has gone.
		if err := files.Mark(t.Context(), queue.Upload{Item: "marker", Target: to.at("gone/" + name)}); err == nil {
			t.Errorf("%s: there is no such folder", kind)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := files.Mark(ctx, u); err == nil {
			t.Errorf("%s: it was too late", kind)
		}
		to.wantNone(t, "gone", "dir/"+name)
	}
	for kind, to := range map[string]*target{"memory": memory(t), "s3": s3Bucket(t, nil, nil)} {
		if err := files.Mark(t.Context(), queue.Upload{Item: "marker", Target: to.at("dir/" + name)}); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if len(files.items) != 0 {
		t.Errorf("%d uploads are remembered", len(files.items))
	}
}

// The connection ends at a request of the first try. The marker of the second one says as much about the target as one that was
// written at once.
func TestMarkAgain(t *testing.T) {
	t.Parallel()
	makers := maps.Clone(faultyServers)
	makers["crypt"] = func(t testing.TB, f *faults) *target {
		return throughRclone(t, connect(t, "crypt", "", map[string]string{"remote": faultySFTP(t, f, false).id + ":", "password": obscure.MustObscure("crypt-pass-1")}))
	}
	for server, make := range makers {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			f := &faults{}
			to, files := make(t, f), New(runtime)
			mark := func(fates map[int]fate) (step time.Duration, requests []string, err error) {
				u := queue.Upload{Item: fmt.Sprintf("m%d", number.Add(1)), Target: to.at("")}
				u.Target.Path = partial(u)
				f.arm(t, fates)
				first := files.Mark(t.Context(), u)
				requests = f.requests()
				f.disarm()
				if err = files.Mark(t.Context(), u); err == nil {
					step, err = files.TimeStep(t.Context(), u)
				}
				return step, requests, errors.Join(err, files.Discard(t.Context(), u), first)
			}
			want, requests, err := mark(nil)
			if err != nil {
				t.Fatal(err)
			}
			for at := range requests {
				for _, is := range []fate{lost, mute} {
					if step, _, err := mark(map[int]fate{at + 1: is}); step != want {
						t.Errorf("request %d %s, fate %d: the step is %v, want %v; %v", at+1, requests[at], is, step, want, err)
					}
				}
			}
		})
	}
}

// stepOfDisk is the smallest step between two times of a file on this computer.
var stepOfDisk = map[bool]time.Duration{false: time.Nanosecond, true: 100 * time.Nanosecond}[system.GOOS == "windows"]

// Such a file cannot even be read.
func TestMarkOverAnUnfinishedOne(t *testing.T) {
	t.Parallel()
	below := localDisk(t)
	to := throughRclone(t, connect(t, "crypt", "", map[string]string{"remote": below.root, "password": obscure.MustObscure("crypt-pass-1"), "filename_encryption": "off", "suffix": "none"}))
	for i, content := range []string{"", "RCLONE\x00\x00123"} {
		files, u := New(runtime), queue.Upload{Item: fmt.Sprint("m", i), Target: to.at("")}
		u.Target.Path = partial(u)
		below.write(partial(u), content)
		if err := files.Mark(t.Context(), u); err != nil {
			t.Errorf("%q: %v", content, err)
		}
		if step, err := files.TimeStep(t.Context(), u); err != nil || step != stepOfDisk {
			t.Errorf("%q: the step is %v, %v", content, step, err)
		}
	}
}

func TestStepOf(t *testing.T) {
	at := func(text string) *time.Time {
		shown, err := time.Parse("2006-01-02 15:04:05", text)
		if err != nil {
			t.Fatal(err)
		}
		return &shown
	}
	for _, test := range []struct {
		shown *time.Time
		want  time.Duration
	}{
		{&markTime, time.Nanosecond},
		{at("2001-02-03 04:05:07.1234567"), 100 * time.Nanosecond},
		{at("2001-02-03 04:05:07.123456"), time.Microsecond},
		{at("2001-02-03 04:05:07.123457"), time.Microsecond}, // rounded
		{at("2001-02-03 04:05:07.123"), time.Millisecond},
		{at("2001-02-03 04:05:07.12"), 10 * time.Millisecond},
		{at("2001-02-03 04:05:07"), time.Second},
		{at("2001-02-03 04:05:06"), 2 * time.Second},
		{at("2001-02-03 04:05:08"), 2 * time.Second},
		{nil, 0},
		{at("2001-02-03 04:05:00"), 0},
		{at("2001-02-03 00:00:00"), 0},
		{at("2001-02-03 07:05:07"), 0}, // the clock of another zone
		{at("2001-02-03 04:05:07.2"), 0},
		{at("2026-12-25 04:05:07"), 0},
	} {
		if got := stepOf(test.shown); got != test.want {
			t.Errorf("%v: %v, want %v", test.shown, got, test.want)
		}
	}
}

// What the marker says about the target holds for a copy as well.
func TestTimeStep(t *testing.T) {
	t.Parallel()
	files, source := New(runtime), localDisk(t)
	source.write("a", "A")
	then := time.Date(2024, 5, 6, 7, 8, 9, 987654321, time.UTC)
	if err := os.Chtimes(filepath.Join(source.root, "a"), then, then); err != nil {
		t.Fatal(err)
	}
	keeps, _ := sftpServer(t, testssh.Config{})
	ignores, _ := sftpServer(t, testssh.Config{IgnoresTimes: true})
	for name, test := range map[string]struct {
		make func(t *testing.T) *target
		want time.Duration
	}{
		"local":              {func(t *testing.T) *target { return localDisk(t) }, stepOfDisk},
		"sftp":               {func(*testing.T) *target { return keeps }, time.Second},
		"sftp without times": {func(*testing.T) *target { return ignores }, 0},
		"openssh":            {func(t *testing.T) *target { return openSSH(t, nil) }, time.Second},
		"smb":                {func(t *testing.T) *target { return smbShare(t, "data", nil) }, 100 * time.Nanosecond},
		"webdav":             {func(t *testing.T) *target { return webDAV(t, nil) }, 0},
		"ftp":                {func(t *testing.T) *target { return ftpServer(t, ftpConfig{}) }, 0},
		"vsftpd":             {func(t *testing.T) *target { return realFTP(t, "vsftpd", "") }, 0},
		// The copies keep their times there, but only a question about one file shows them. An update has only the lists.
		"vsftpd that sets times": {func(t *testing.T) *target {
			to := realFTP(t, "vsftpd", "")
			c, err := connections.Connection(to.id)
			if err != nil {
				t.Fatal(err)
			}
			options := maps.Clone(c.Options)
			options["writing_mdtm"] = "true"
			return onDisk(t, connect(t, "ftp", "", options), to.root)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			to := test.make(t)
			marker := queue.Upload{Item: "marker", Target: to.at("fb-marker.partial")}
			if _, err := files.TimeStep(t.Context(), marker); err == nil {
				t.Error("there is no marker")
			}
			if err := files.Mark(t.Context(), marker); err != nil {
				t.Fatal(err)
			}
			step, err := files.TimeStep(t.Context(), marker)
			if err != nil || step != test.want {
				t.Errorf("got %v, %v, want %v", step, err, test.want)
			}
			copyTo(t, files, source.at("a"), to.at("a"))
			entry, err := files.Look(t.Context(), to.at("a"))
			if err != nil {
				t.Fatal(err)
			}
			if isKept := entry.MTime != nil && entry.MTime.Sub(then).Abs() < step; isKept != (test.want > 0) {
				t.Errorf("the copy has the time %v", entry.MTime)
			}
		})
	}
}
