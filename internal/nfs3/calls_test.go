package nfs3_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

func at(seconds, nanos int64) time.Time { return time.Unix(seconds, nanos) }

// attr has another number everywhere.
func attr(n uint64) *nfs3.Attr {
	return &nfs3.Attr{
		Type: nfs3.Regular, Mode: 0o7640, Links: uint32(n + 1), UID: uint32(n + 2), GID: uint32(n + 3), Size: n + 1<<40, Used: n + 1<<41, FileSystem: n + 1<<60,
		FileID: n + 1<<61, ATime: at(int64(n)+4, 999999999), MTime: at(int64(n)+5, 1), CTime: at(1<<32-1, int64(n)+6),
	}
}

func change(n uint64) nfs3.Change {
	before := attr(n)
	return nfs3.Change{Before: &nfs3.Attr{Size: before.Size, MTime: before.MTime, CTime: before.CTime}, After: attr(n + 10)}
}

// What a handler is asked and answers comes to the other side as it is, also with an error.
func TestEveryCall(t *testing.T) {
	h, dir := nfs3.Handle(strings.Repeat("\x00\xff", 32)), nfs3.Handle("x")
	by := &nfs3.Caller{UID: 501, GID: 20, Groups: []uint32{20, 12, 61}}
	later := at(1800000000, 5)
	some := nfs3.SetAttr{Mode: new(uint32(0o600)), GID: new(uint32(7)), Size: new(uint64(1 << 33)), ATime: &time.Time{}, MTime: &later}
	small := attr(1)
	small.Size = 1<<40 + 5
	made := nfs3.Made{Handle: h, Attr: attr(20), Directory: change(30)}
	type results = []any
	one := func(v any, err error) (results, error) { return results{v}, err }
	for name, c := range map[string]struct {
		call      func(ctx context.Context, to nfs3.Handler) (results, error)
		give      results
		withError results // what of that comes with an error; nil is nothing
	}{
		"Mount": {func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Mount(ctx, by, "/a b/ü")) }, results{h}, nil},
		"Mount for nobody": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Mount(ctx, nil, "")) }, results{h}, nil,
		},
		"Unmounted": {func(_ context.Context, to nfs3.Handler) (results, error) { to.Unmounted("/a"); return nil, nil }, nil, nil},
		"GetAttr":   {func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.GetAttr(ctx, h)) }, results{attr(1)}, nil},
		"Access": {func(ctx context.Context, to nfs3.Handler) (results, error) {
			may, attr, err := to.Access(ctx, by, h, nfs3.AccessRead|nfs3.AccessExecute|nfs3.AccessModify)
			return results{may, attr}, err
		}, results{nfs3.AccessRead | nfs3.AccessExecute, attr(1)}, results{nfs3.Access(0), attr(1)}},
		"Lookup": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Lookup(ctx, dir, "ü.txt")) },
			results{nfs3.Lookup{Handle: h, Attr: attr(1), Directory: attr(2)}}, results{nfs3.Lookup{Directory: attr(2)}},
		},
		"Lookup without attributes": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Lookup(ctx, dir, "..")) }, results{nfs3.Lookup{Handle: h}}, nil,
		},
		"ReadLink": {func(ctx context.Context, to nfs3.Handler) (results, error) {
			target, attr, err := to.ReadLink(ctx, h)
			return results{target, attr}, err
		}, results{"../to/this", attr(1)}, results{"", attr(1)}},
		"Read": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Read(ctx, h, 1<<40, 6)) },
			results{nfs3.Read{Data: []byte("hello"), IsEnd: true, Attr: small}}, results{nfs3.Read{Attr: small}},
		},
		"Read more than there is room for": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Read(ctx, h, 0, nfs3.MostData))
			},
			results{nfs3.Read{Data: bytes.Repeat([]byte("8 bytes "), nfs3.MostData/8)}}, nil,
		},
		"FSStat": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.FSStat(ctx, h)) },
			results{nfs3.FSStat{attr(1), 1 << 50, 2 << 50, 3 << 50, 4 << 50, 5 << 50, 6 << 50, 7 * time.Second}}, results{nfs3.FSStat{Attr: attr(1)}},
		},
		"FSInfo": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.FSInfo(ctx, h)) },
			results{nfs3.FSInfo{attr(1), nfs3.MostData, 2, 65536, 4, 5, 1 << 62, 1500 * time.Millisecond, true, false, true}}, results{nfs3.FSInfo{Attr: attr(1)}},
		},
		"PathConf": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.PathConf(ctx, h)) },
			results{nfs3.PathConf{attr(1), 2, 255, true, false, true}}, results{nfs3.PathConf{Attr: attr(1)}},
		},
		"SetAttr": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.SetAttr(ctx, by, h, some, &later))
			},
			results{change(1)}, results{change(1)},
		},
		"SetAttr of nothing": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.SetAttr(ctx, by, h, nfs3.SetAttr{UID: new(uint32(3)), ATime: &later}, nil))
			}, results{nfs3.Change{}}, nil,
		},
		"Write": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Write(ctx, h, 1<<41, []byte("seven.."), nfs3.DataSync))
			},
			results{nfs3.Write{Count: 6, Committed: nfs3.FileSync, Verifier: nfs3.Verifier{1, 7: 8}, Change: change(1)}}, results{nfs3.Write{Change: change(1)}},
		},
		"Write much": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Write(ctx, h, 0, bytes.Repeat([]byte("8 bytes "), nfs3.MostData/8), nfs3.Unstable))
			}, results{nfs3.Write{Count: nfs3.MostData}}, nil,
		},
		"Commit": {func(ctx context.Context, to nfs3.Handler) (results, error) {
			v, change, err := to.Commit(ctx, h, 1<<42, 9)
			return results{v, change}, err
		}, results{nfs3.Verifier{1, 7: 8}, change(1)}, results{nfs3.Verifier{}, change(1)}},
		"Create": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Create(ctx, by, dir, "a", nfs3.Create{Attr: some}))
			}, results{made}, results{nfs3.Made{Directory: made.Directory}},
		},
		"Create guarded": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Create(ctx, by, dir, "a", nfs3.Create{IsGuarded: true, Attr: some}))
			}, results{nfs3.Made{}}, nil,
		},
		"Create once": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.Create(ctx, by, dir, "a", nfs3.Create{Verifier: &nfs3.Verifier{9, 7: 1}}))
			}, results{made}, results{nfs3.Made{Directory: made.Directory}},
		},
		"MkDir": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.MkDir(ctx, by, dir, "a", some))
			},
			results{made}, results{nfs3.Made{Directory: made.Directory}},
		},
		"SymLink": {
			func(ctx context.Context, to nfs3.Handler) (results, error) {
				return one(to.SymLink(ctx, by, dir, "a", "/where/it leads", some))
			}, results{made}, results{nfs3.Made{Directory: made.Directory}},
		},
		"Remove": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.Remove(ctx, dir, "a")) },
			results{change(1)}, results{change(1)},
		},
		"RmDir": {
			func(ctx context.Context, to nfs3.Handler) (results, error) { return one(to.RmDir(ctx, dir, "a")) },
			results{change(1)}, results{change(1)},
		},
		"Rename": {func(ctx context.Context, to nfs3.Handler) (results, error) {
			source, target, err := to.Rename(ctx, h, "a", dir, "b")
			return results{source, target}, err
		}, results{change(1), change(2)}, results{change(1), change(2)}},
		"Link": {func(ctx context.Context, to nfs3.Handler) (results, error) {
			attr, dir, err := to.Link(ctx, h, dir, "b")
			return results{attr, dir}, err
		}, results{attr(1), change(2)}, results{attr(1), change(2)}},
	} {
		t.Run(name, func(t *testing.T) {
			direct := &puppet{}
			_, _ = c.call(t.Context(), direct)
			p := &puppet{told: told{give: c.give}}
			client := start(t, p, nfs3.Limits{}).client(t)
			check := func(want results, wantErr error) {
				t.Helper()
				got, err := c.call(t.Context(), client)
				if err != wantErr {
					t.Fatalf("got %v, want %v", err, wantErr)
				}
				if !reflect.DeepEqual(p.asked(), direct.asked()) {
					t.Errorf("the handler was asked\n%.500v, not\n%.500v", p.asked(), direct.asked())
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the client got\n%.900s, not\n%.900s", show(got), show(want))
				}
			}
			check(c.give, nil)
			if name == "Unmounted" {
				return
			}
			p.tell(fmt.Errorf("with a text: %w", nfs3.ErrAcces), c.give...)
			if c.withError == nil {
				for _, v := range c.give {
					c.withError = append(c.withError, reflect.Zero(reflect.TypeOf(v)).Interface())
				}
			}
			check(c.withError, nfs3.ErrAcces)
		})
	}
}

func show(all []any) string {
	var b strings.Builder
	for _, v := range all {
		fmt.Fprintf(&b, "%+v ", v)
		for i := range reflect.ValueOf(v).NumField() * bit(reflect.ValueOf(v).Kind() == reflect.Struct) {
			if f := reflect.ValueOf(v).Field(i); f.Kind() == reflect.Pointer && !f.IsNil() {
				fmt.Fprintf(&b, "[%d: %+v] ", i, f.Elem())
			}
		}
	}
	return b.String()
}

func bit(is bool) int {
	if is {
		return 1
	}
	return 0
}

// The bytes come from a client that somebody else has written, in C, see testdata/libnfs.txt.
func TestCallsOfAnotherClient(t *testing.T) {
	by := &nfs3.Caller{UID: 1000, GID: 1000}
	h := func(n int) nfs3.Handle { return nfs3.Handle(fmt.Sprintf("%032d", n)) }
	want := map[string][]any{
		"MNT":     {"Mount", by, "/secret"},
		"UMNT":    {"Unmounted", "/secret"},
		"NULL":    nil,
		"FSINFO":  {"FSInfo", h(1)},
		"GETATTR": {"GetAttr", h(1)},
		"LOOKUP":  {"Lookup", h(1), "hello.txt"},
		// How many fit into 8 KiB, see TestLists.
		"READDIRPLUS": {"ReadDir", h(1), uint64(0), nfs3.Verifier{}, true, 51},
		"ACCESS":      {"Access", by, h(8), nfs3.AccessRead},
		"READ":        {"Read", h(8), uint64(6), uint32(nfs3.MostData)},
		"CREATE":      {"Create", by, h(2), "new.txt", nfs3.Create{Attr: nfs3.SetAttr{Mode: new(uint32(0o640))}}},
		"WRITE":       {"Write", h(6014), uint64(0), "written", nfs3.Unstable},
		"COMMIT":      {"Commit", h(6014), uint64(0), uint32(0)},
		"MKDIR":       {"MkDir", by, h(1), "made", nfs3.SetAttr{Mode: new(uint32(0o755))}},
		"RENAME":      {"Rename", h(2), "new.txt", h(6016), "other.txt"},
		"SYMLINK":     {"SymLink", by, h(1), "link", "made/other.txt", nfs3.SetAttr{Mode: new(uint32(0o777))}},
		"READLINK":    {"ReadLink", h(6019)},
		"LINK":        {"Link", h(6014), h(1), "hard"},
		"SETATTR":     {"SetAttr", by, h(6014), nfs3.SetAttr{ATime: new(at(1000, 5000)), MTime: new(at(2000, 6000))}, (*time.Time)(nil)},
		"FSSTAT":      {"FSStat", h(1)},
		"MKNOD":       nil,
		"REMOVE":      {"Remove", h(1), "hard"},
		"RMDIR":       {"RmDir", h(1), "made"},
	}
	for name, record := range captured(t) {
		p := &puppet{told: told{err: nfs3.ErrAcces}}
		client := start(t, p, nfs3.Limits{}).client(t)
		if _, err := client.Send(t.Context(), record); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if wanted, ok := want[name]; !ok || !reflect.DeepEqual(p.asked(), wanted) {
			t.Errorf("%s: the handler was asked %v, not %v", name, p.asked(), wanted)
		}
		delete(want, name)
	}
	for name := range want {
		t.Errorf("there is no %s", name)
	}
}

func captured(t testing.TB) map[string][]byte {
	t.Helper()
	f, err := os.Open("testdata/libnfs.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	all := map[string][]byte{}
	for lines := bufio.NewScanner(f); lines.Scan(); {
		if name, text, _ := strings.Cut(lines.Text(), " "); name != "#" {
			if all[name], err = hex.DecodeString(text); err != nil {
				t.Fatal(err)
			}
		}
	}
	return all
}

// plain takes the comments and the spaces out of bytes that were written by hand.
func plain(t testing.TB, text string) []byte {
	t.Helper()
	var all strings.Builder
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "--")
		all.WriteString(strings.Join(strings.Fields(line), ""))
	}
	b, err := hex.DecodeString(all.String())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const (
	noAuth   = "00000000 00000000 00000000 00000000 -- AUTH_NONE for who asks and for the proof\n"
	accepted = "00000001 00000000 00000000 00000000 -- an answer, accepted, AUTH_NONE\n"
	someAttr = `
		00000002 000001ed 00000003 000001f5 00000014 -- a folder, 0755, 3 links, 501, 20
		00000000 00000400 00000000 00001000          -- size, used
		00000000 00000000                            -- no device
		00000000 000000fb 00000001 00000002          -- file system, number
		65920080 00000001 65920081 00000002 65920082 00000003`
)

// These were written by hand from the text of RFC 5531 and RFC 1813.
func TestBytesOfTheRFC(t *testing.T) {
	folder := &nfs3.Attr{
		Type: nfs3.Directory, Mode: 0o755, Links: 3, UID: 501, GID: 20, Size: 1024, Used: 4096, FileSystem: 0xfb, FileID: 1<<32 + 2,
		ATime: at(1704067200, 1), MTime: at(1704067201, 2), CTime: at(1704067202, 3),
	}
	for name, c := range map[string]struct {
		h            *puppet
		call, answer string
	}{
		"NULL": {&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000000` + noAuth, `0000002a` + accepted + `00000000`},
		"GETATTR": {
			&puppet{told: told{give: []any{folder}}}, `0000002a 00000000 00000002 000186a3 00000003 00000001` + noAuth + `00000003 61626300`,
			`0000002a` + accepted + `00000000 00000000` + someAttr,
		},
		"GETATTR of what is gone": {
			&puppet{told: told{err: nfs3.ErrStale}}, `0000002a 00000000 00000002 000186a3 00000003 00000001` + noAuth + `00000003 61626300`,
			`0000002a` + accepted + `00000000 00000046`,
		},
		"READ": {
			&puppet{told: told{give: []any{nfs3.Read{Data: []byte("hello"), IsEnd: true, Attr: folder}}}},
			`0000002a 00000000 00000002 000186a3 00000003 00000006` + noAuth + `00000003 61626300 00000000 000003fb 00008000`,
			`0000002a` + accepted + `00000000 00000000
			00000001` + someAttr + `
			00000005 00000001 -- count, end
			00000005 68656c6c 6f000000`,
		},
		"READDIR": {
			&puppet{told: told{give: []any{nfs3.List{
				Directory: folder, Parent: 1, Verifier: nfs3.Verifier{1, 2, 3, 4, 5, 6, 7, 8}, Entries: []nfs3.Entry{{FileID: 5, Name: "a.txt", Cookie: 1 << 32}}, IsEnd: true,
			}}}},
			`0000002a 00000000 00000002 000186a3 00000003 00000010` + noAuth + `00000003 61626300 00000000 00000000 00000000 00000000 00001000`,
			`0000002a` + accepted + `00000000 00000000
			00000001` + someAttr + `
			01020304 05060708
			00000001 00000001 00000002 00000001 2e000000 00000000 00000001
			00000001 00000000 00000001 00000002 2e2e0000 00000000 00000002
			00000001 00000000 00000005 00000005 612e7478 74000000 00000001 00000000
			00000000 00000001 -- no more, and that is the end`,
		},
		"MNT": {
			&puppet{told: told{give: []any{nfs3.Handle("abcde")}}}, `0000002a 00000000 00000002 000186a5 00000003 00000001` + noAuth + `00000002 2f610000`,
			`0000002a` + accepted + `00000000 00000000 00000005 61626364 65000000 00000001 00000001 -- one flavor, AUTH_SYS`,
		},
		"MNT of something else": {
			&puppet{told: told{err: nfs3.ErrStale}},
			`0000002a 00000000 00000002 000186a5 00000003 00000001` + noAuth + `00000002 2f610000`,
			`0000002a` + accepted + `00000000 00002716 -- MNT3ERR_SERVERFAULT, because MOUNT has no other`,
		},
		"UMNT of macOS": {&puppet{}, `0000002a 00000000 00000002 000186a5 00000001 00000003` + noAuth + `00000002 2f610000`, `0000002a` + accepted + `00000000`},
		"DUMP":          {&puppet{}, `0000002a 00000000 00000002 000186a5 00000003 00000002` + noAuth, `0000002a` + accepted + `00000000 00000000`},
		"UMNTALL":       {&puppet{}, `0000002a 00000000 00000002 000186a5 00000003 00000004` + noAuth, `0000002a` + accepted + `00000000`},
		"EXPORT":        {&puppet{}, `0000002a 00000000 00000002 000186a5 00000003 00000005` + noAuth, `0000002a` + accepted + `00000000 00000000`},

		"another version of RPC": {&puppet{}, `0000002a 00000000 00000003 000186a3 00000003 00000000` + noAuth, `0000002a 00000001 00000001 00000000 00000002 00000002`},
		"another program":        {&puppet{}, `0000002a 00000000 00000002 000186a0 00000002 00000003` + noAuth, `0000002a` + accepted + `00000001`},
		"NFS 4":                  {&puppet{}, `0000002a 00000000 00000002 000186a3 00000004 00000001` + noAuth, `0000002a` + accepted + `00000002 00000003 00000003`},
		"MOUNT 4":                {&puppet{}, `0000002a 00000000 00000002 000186a5 00000004 00000001` + noAuth, `0000002a` + accepted + `00000002 00000001 00000003`},
		"MNT of version 1":       {&puppet{}, `0000002a 00000000 00000002 000186a5 00000001 00000001` + noAuth + `00000002 2f610000`, `0000002a` + accepted + `00000003`},
		"procedure 22":           {&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000016` + noAuth, `0000002a` + accepted + `00000003`},
		"procedure 6 of MOUNT":   {&puppet{}, `0000002a 00000000 00000002 000186a5 00000003 00000006` + noAuth, `0000002a` + accepted + `00000003`},
		"no arguments":           {&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000001` + noAuth, `0000002a` + accepted + `00000004`},
		"half of a handle":       {&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000001` + noAuth + `00000005 61626364`, `0000002a` + accepted + `00000004`},
		"a handle of 65 bytes": {
			&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000001` + noAuth + `00000041` + strings.Repeat("00", 68), `0000002a` + accepted + `00000004`,
		},
		"a path of 4 GiB": {&puppet{}, `0000002a 00000000 00000002 000186a5 00000003 00000001` + noAuth + `ffffffff`, `0000002a` + accepted + `00000004`},
		"a write that is longer than it says": {
			&puppet{},
			`0000002a 00000000 00000002 000186a3 00000003 00000007` + noAuth + `00000001 61000000 00000000 00000000 00000001 00000000 00000002 61620000`,
			`0000002a` + accepted + `00000004`,
		},
		"Kerberos": {
			&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000000 00000006 00000000 00000000 00000000`,
			`0000002a 00000001 00000001 00000001 00000001`,
		},
		"AUTH_SYS of none": {
			&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000000 00000001 00000000 00000000 00000000`,
			`0000002a 00000001 00000001 00000001 00000001`,
		},
		"17 groups": {
			&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000000
			00000001 00000058 00000000 00000000 00000001 00000001 00000011` + strings.Repeat("00000001", 17) + `00000000 00000000`,
			`0000002a 00000001 00000001 00000001 00000001`,
		},
		"a proof of 4 GiB": {
			&puppet{}, `0000002a 00000000 00000002 000186a3 00000003 00000000 00000000 00000000 00000000 ffffffff`,
			`0000002a 00000001 00000001 00000001 00000003`,
		},
	} {
		s := start(t, c.h, nfs3.Limits{})
		got, err := s.client(t).Send(t.Context(), plain(t, c.call))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if want := plain(t, c.answer); !bytes.Equal(got, want) {
			t.Errorf("%s: the answer is\n%x, not\n%x", name, got, want)
		}
	}
}

// A name is part of a path for most handlers. So one that leads elsewhere must not come to them.
func TestNamesThatAreNone(t *testing.T) {
	p := &puppet{told: told{give: []any{nfs3.Lookup{Handle: "x"}}}}
	c := start(t, p, nfs3.Limits{}).client(t)
	ctx := t.Context()
	calls := map[string]func(name string) error{
		"Lookup":    func(name string) error { _, err := c.Lookup(ctx, "d", name); return err },
		"Create":    func(name string) error { _, err := c.Create(ctx, nil, "d", name, nfs3.Create{}); return err },
		"MkDir":     func(name string) error { _, err := c.MkDir(ctx, nil, "d", name, nfs3.SetAttr{}); return err },
		"SymLink":   func(name string) error { _, err := c.SymLink(ctx, nil, "d", name, "../..", nfs3.SetAttr{}); return err },
		"Link":      func(name string) error { _, _, err := c.Link(ctx, "f", "d", name); return err },
		"Remove":    func(name string) error { _, err := c.Remove(ctx, "d", name); return err },
		"RmDir":     func(name string) error { _, err := c.RmDir(ctx, "d", name); return err },
		"Rename":    func(name string) error { _, _, err := c.Rename(ctx, "d", name, "d", "a"); return err },
		"Rename to": func(name string) error { _, _, err := c.Rename(ctx, "d", "a", "d", name); return err },
		"MkPipe":    func(name string) error { _, err := c.MkPipe(ctx, "d", name); return err },
	}
	for call, ask := range calls {
		for name, want := range map[string]nfs3.Status{
			"": nfs3.ErrInval, "a/b": nfs3.ErrInval, "/": nfs3.ErrInval, "a\x00": nfs3.ErrInval, strings.Repeat("a", 1025): nfs3.ErrNameTooLong,
			".": 1, "..": 1,
		} {
			p.note()
			if want == 1 {
				switch call {
				case "Lookup":
					want = nfs3.OK
				case "Remove", "RmDir", "Rename", "Rename to":
					want = nfs3.ErrInval
				default:
					want = nfs3.ErrExist
				}
			}
			if err := ask(name); want == nfs3.OK && err != nil || want != nfs3.OK && err != want {
				t.Errorf("%s of %.10q: got %v, want %v", call, name, err, want)
			}
			if got := p.asked(); want != nfs3.OK && len(got) > 0 {
				t.Errorf("%s of %.10q: the handler was asked %v", call, name, got)
			}
		}
	}
	if _, err := c.MkPipe(ctx, "d", "a"); err != nfs3.ErrNotSupp {
		t.Errorf("a pipe: got %v", err)
	}
}

func TestPlacesBehindTheEndOfAllFiles(t *testing.T) {
	p := &puppet{}
	c := start(t, p, nfs3.Limits{}).client(t)
	const last = 1<<63 - 1
	_, read := c.Read(t.Context(), "f", last-3, 4)
	_, write := c.Write(t.Context(), "f", 1<<64-1, []byte("ab"), nfs3.FileSync)
	_, _, commit := c.Commit(t.Context(), "f", last, 1)
	_, cut := c.SetAttr(t.Context(), nil, "f", nfs3.SetAttr{Size: new(uint64(last + 1))}, nil)
	if read != nfs3.ErrInval || write != nfs3.ErrFBig || commit != nfs3.ErrInval || cut != nfs3.ErrFBig || len(p.asked()) > 0 {
		t.Errorf("got %v, %v, %v, %v, and the handler was asked %v", read, write, commit, cut, p.asked())
	}
	p.tell(nil, nfs3.Read{IsEnd: true, Attr: attr(0)})
	if r, err := c.Read(t.Context(), "f", last-4, 4); err != nil || !r.IsEnd {
		t.Errorf("the last ones: got %v, %v", r, err)
	}
	// More than one call can read is cut, and the client asks for the rest.
	p.tell(nil, nfs3.Read{Data: []byte("a part")})
	if _, err := c.Read(t.Context(), "f", 0, 1<<31); err != nil || p.asked()[3] != uint32(nfs3.MostData) {
		t.Errorf("got %v, and the handler was asked %v", err, p.asked())
	}
}

// What a handler must not say becomes an error for the program and a line in the log, and never a file with a hole or a list without an end.
func TestFaultsOfAHandler(t *testing.T) {
	p := &puppet{}
	s := start(t, p, nfs3.Limits{})
	c := s.client(t)
	ctx := t.Context()
	read := func() error { _, err := c.Read(ctx, "f", 0, 5); return err }
	lookup := func() error { _, err := c.Lookup(ctx, "d", "a"); return err }
	write := func() error { _, err := c.Write(ctx, "f", 0, []byte("ab"), nfs3.FileSync); return err }
	list := func() error { _, err := c.ReadDir(ctx, "d", 0, nfs3.Verifier{}, true, 0); return err }
	entry := func(e nfs3.Entry) any { return nfs3.List{Directory: attr(1), Entries: []nfs3.Entry{e}} }
	for name, one := range map[string]struct {
		call func() error
		give any
		err  error
	}{
		"another error":            {read, nfs3.Read{}, errors.New("a fault")},
		"nothing, but not the end": {read, nfs3.Read{}, nil},
		"too many bytes":           {read, nfs3.Read{Data: []byte("sixsix")}, nil},
		"the end before the size":  {read, nfs3.Read{Data: []byte("four"), IsEnd: true, Attr: &nfs3.Attr{Size: 5}}, nil},
		"an end without a size":    {read, nfs3.Read{Data: []byte("four"), IsEnd: true}, nil},
		"no handle":                {lookup, nfs3.Lookup{}, nil},
		"a long handle":            {lookup, nfs3.Lookup{Handle: nfs3.Handle(strings.Repeat("a", 65))}, nil},
		"nothing is written":       {write, nfs3.Write{Committed: nfs3.FileSync}, nil},
		"too much is written":      {write, nfs3.Write{Count: 3, Committed: nfs3.FileSync}, nil},
		"only in memory":           {write, nfs3.Write{Count: 2}, nil},
		"no attributes":            {func() error { _, err := c.GetAttr(ctx, "f"); return err }, (*nfs3.Attr)(nil), nil},
		"a list without an end":    {list, nfs3.List{Directory: attr(1)}, nil},
		"an entry without a name":  {list, entry(nfs3.Entry{Cookie: 3}), nil},
		"an entry in a folder":     {list, entry(nfs3.Entry{Name: "a/b", Cookie: 3}), nil},
		"the cookie of ..":         {list, entry(nfs3.Entry{Name: "a", Cookie: 2}), nil},
		"a long handle in a list":  {list, entry(nfs3.Entry{Name: "a", Cookie: 3, Handle: nfs3.Handle(strings.Repeat("a", 65))}), nil},
		"a panic":                  {lookup, "no Lookup", nil},
	} {
		p.tell(one.err, one.give)
		if err := one.call(); err != nfs3.ErrServerFault {
			t.Errorf("%s: got %v", name, err)
		}
		if text := s.log.taken(); strings.Count(text, "a call of the system has failed") != 1 {
			t.Errorf("%s: the log has %q", name, text)
		}
	}
	p.tell(nfs3.ErrNoEnt)
	if err := lookup(); err != nfs3.ErrNoEnt {
		t.Errorf("after all that: got %v", err)
	}
}

func TestTimesWithoutAPlace(t *testing.T) {
	p := &puppet{}
	c := start(t, p, nfs3.Limits{}).client(t)
	for _, one := range []struct{ t, want time.Time }{
		{time.Time{}, at(0, 0)}, {at(-1, 999), at(0, 0)}, {at(1<<32-1, 7), at(1<<32-1, 7)}, {at(1<<32, 7), at(1<<32-1, 0)}, {at(1, 0).UTC(), at(1, 0)},
	} {
		p.tell(nil, &nfs3.Attr{MTime: one.t})
		if a, err := c.GetAttr(t.Context(), "f"); err != nil || !a.MTime.Equal(one.want) {
			t.Errorf("%v: got %v, %v", one.t, a, err)
		}
	}
}
