package copies

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// fills gives a field something that it does not have by itself.
func fills(t *testing.T, field reflect.Value, name string) {
	t.Helper()
	switch is := field.Addr().Interface().(type) {
	case *string:
		*is = "etag:\xffü" + name
	case *bool:
		*is = true
	case *uint32:
		*is = 0o4750
	case *wire.EntryKind:
		*is = "another kind"
	case **int64:
		size := int64(1) << 40
		*is = &size
	case **string:
		text := "next " + name
		*is = &text
	case **time.Time:
		at := time.Date(1890, 1, 2, 3, 4, 5, 678_901_234, time.UTC)
		*is = &at
	case *[]string:
		*is = []string{"", "one " + name, "two"}
	case *[]wire.Entry:
		*is = []wire.Entry{{Name: "in " + name, Path: "docs/in " + name, Kind: wire.Folder}}
	default:
		t.Fatalf("%s has the type %s, which no record has: say in packed.go how it is written, and give the format a new number", name, field.Type())
	}
}

// A new field in wire stops this test until somebody has put it into the records. Each field is there alone, so that none can hide behind another one.
func TestEveryFieldIsPacked(t *testing.T) {
	there, back := func(l wire.Listing) (wire.Listing, error) {
		record, err := packListing("docs", "", l)
		if err != nil {
			return wire.Listing{}, err
		}
		return unpackListing("docs", "", record)
	}, func(name string, got, want any, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v: %v", name, got, want, err)
		}
	}
	all := wire.Listing{}
	for i := range reflect.TypeFor[wire.Listing]().NumField() {
		name := reflect.TypeFor[wire.Listing]().Field(i).Name
		l := wire.Listing{}
		fills(t, reflect.ValueOf(&l).Elem().Field(i), name)
		fills(t, reflect.ValueOf(&all).Elem().Field(i), name)
		got, err := there(l)
		back(name, got, l, err)
	}
	full := wire.Entry{}
	for i := range reflect.TypeFor[wire.Entry]().NumField() {
		name := reflect.TypeFor[wire.Entry]().Field(i).Name
		e := wire.Entry{}
		fills(t, reflect.ValueOf(&e).Elem().Field(i), name)
		fills(t, reflect.ValueOf(&full).Elem().Field(i), name)
		l := wire.Listing{Entries: []wire.Entry{{Name: "before"}, e, {Name: "behind"}}}
		got, err := there(l)
		back("an entry with "+name, got, l, err)
		record, err := packVersion("docs", e, wire.Entry{})
		if err != nil {
			t.Fatal(err)
		}
		was, now, err := unpackVersion("docs", record)
		back("a version with "+name, []wire.Entry{was, now}, []wire.Entry{e, {}}, err)
	}
	all.Entries = append(all.Entries, full, full)
	got, err := there(all)
	back("all of them", got, all, err)
	// What is empty is not what is missing.
	empty := wire.Listing{Entries: []wire.Entry{}, Warnings: []string{}, Dead: []string{}}
	got, err = there(empty)
	back("an empty list", got, empty, err)
}

// The paths of a list are those of its folder, so a folder with another name has the same record.
func TestRecordsSayNothingOfTheirFolder(t *testing.T) {
	l := wire.Listing{Entries: []wire.Entry{{Name: "a", Path: "one/a", Kind: wire.File}, {Name: "\xff", Path: "one/\xff", PathB64: inBase64("one/\xff"), Kind: wire.File}}}
	record, err := packListing("one", "", l)
	if err != nil {
		t.Fatal(err)
	}
	got, err := unpackListing("two/three", "", record)
	if err != nil || got.Entries[0].Path != "two/three/a" || got.Entries[1].PathB64 != inBase64("two/three/\xff") {
		t.Errorf("%+v: %v", got, err)
	}
	if _, err := unpackListing("one", "a", record); err == nil {
		t.Error("a list was taken for the answer about one name")
	}
	if record, err = packListing("one", "a", l); err != nil {
		t.Fatal(err)
	}
	if _, err := unpackListing("one", "", record); err == nil {
		t.Error("the answer about one name was taken for a list")
	}
}

func manyEntries(n int) wire.Listing {
	l := wire.Listing{Complete: true, Warnings: []string{}}
	random := rand.New(rand.NewPCG(1, uint64(n)))
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range n {
		size := random.Int64N(1 << 22)
		mtime := at.Add(time.Duration(random.Int64N(int64(300 * 24 * time.Hour)))).Truncate(time.Second)
		name := "IMG_" + time.Duration(i).String() + "_" + mtime.Format("20060102_150405") + ".jpg"
		l.Entries = append(l.Entries, wire.Entry{Name: name, Path: "photos/" + name, Kind: wire.File, Size: &size, MTime: &mtime, Mode: 0o644})
	}
	return l
}

// A record that is cut or has another byte somewhere is an error or the same list, and never another one, nor an empty one.
func TestBrokenRecords(t *testing.T) {
	l := manyEntries(50)
	l.Lost, l.Dead = "a name", []string{"gone"}
	record, err := packListing("photos", "", l)
	if err != nil {
		t.Fatal(err)
	}
	for length := range len(record) {
		if got, err := unpackListing("photos", "", record[:length]); err == nil && !reflect.DeepEqual(got, l) {
			t.Fatalf("the first %d of %d bytes are a list with %d entries", length, len(record), len(got.Entries))
		}
	}
	for version := range 256 {
		other := slices.Clone(record)
		if other[0] = byte(version); version == format {
			continue
		}
		if _, err := unpackListing("photos", "", other); err == nil {
			t.Fatalf("version %d was read as %d", version, format)
		}
	}
	if _, err := unpackListing("photos", "", append(slices.Clone(record), 0)); err != nil { // what is behind the end of the compression is no part of it, and the print knows
		t.Log(err)
	}
	version, err := packVersion("photos", l.Entries[0], l.Entries[1])
	if err != nil {
		t.Fatal(err)
	}
	for i := range version {
		if _, _, err := unpackVersion("photos", version[:i]); err == nil {
			t.Errorf("the first %d bytes of a version are one", i)
		}
		for bit := range 8 {
			other := slices.Clone(version)
			other[i] ^= 1 << bit
			if _, _, err := unpackVersion("photos", other); err == nil {
				t.Errorf("a version with another bit in byte %d", i)
			}
		}
	}
}

// Whatever is in a record, reading it ends, and needs no more memory than it is worth. The print is no help here, as after a mistake of ours.
func FuzzRecords(f *testing.F) {
	squeezed := func(p []byte) []byte {
		var to bytes.Buffer
		to.WriteByte(format)
		w, _ := flate.NewWriter(&to, 1)
		_, _ = w.Write(p)
		_ = w.Close()
		return to.Bytes()
	}
	p := &packer{folder: "a"}
	p.count(allOfListing &^ isOne)
	p.text("next")
	p.text("lost")
	p.texts([]string{"one"})
	p.texts([]string{"two"})
	p.count(2)
	p.entry(timed(1, time.Unix(1, 2)))
	p.entry(stamped(listed(1, time.Unix(1, 2)), "x", "y"))
	p.byte(end)
	f.Add(p.b)
	f.Add([]byte{1, 0, 0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Fuzz(func(t *testing.T, p []byte) {
		if l, err := unpackListing("a", "", squeezed(p)); err == nil {
			again, err := packListing("a", "", l)
			if err != nil {
				t.Fatal(err)
			}
			if other, err := unpackListing("a", "", again); err != nil || !reflect.DeepEqual(l, other) {
				t.Errorf("%+v became %+v: %v", l, other, err)
			}
		}
		record := append([]byte{format}, p...)
		_, _, _ = unpackVersion("a", binary.BigEndian.AppendUint32(record, crc32.Checksum(record, castagnoli)))
	})
}
