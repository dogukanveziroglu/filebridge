//go:build unix

package acceptance

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/home"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// These tests are about copies that replace files. Those about a server, an engine or another program
// that steps in are in replacefaults_test.go.

// under gives all paths of a tree a folder above them.
func (all tree) under(folder string) tree {
	below := tree{}
	for name, text := range all {
		below[folder+"/"+name] = text
	}
	return below
}

// files counts what is no folder in a tree of readTree.
func (all tree) files() (n int64) {
	for name := range all {
		if !strings.HasSuffix(name, "/") {
			n++
		}
	}
	return n
}

// onDisk returns the path on the disk for one of the API. There, a symbol stands for each control
// character, and a quote sign is before a real symbol and before another quote sign.
func onDisk(at string) string {
	var name strings.Builder
	quoted := false
	for _, r := range at {
		switch {
		case r == '‛' && !quoted:
			quoted = true
			continue
		case !quoted && r >= '␀' && r <= '␟':
			r -= '␀'
		case !quoted && r == '␡':
			r = '\x7f'
		}
		quoted = false
		name.WriteRune(r)
	}
	return name.String()
}

// inJSON shows also what a pointer leads to.
func inJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(data)
}

// ended waits for the end of a copy and compares its numbers.
func (e *engine) ended(id string, want wire.FileCounts) wire.Transfer {
	e.t.Helper()
	t := e.finished(id)
	if t.Files != want || t.InTrash != 0 || t.Reason != nil {
		e.t.Errorf("%s; want %+v", summary(t), want)
		for i, item := range append(e.items(id, wire.ItemFailed), e.items(id, wire.ItemSkipped)...) {
			if i < 10 && item.Error != nil {
				e.t.Logf("%s %q: %s: %s", item.State, item.Source.Path, item.Error.Code, item.Error.Message)
			}
		}
	}
	return t
}

// wantVersions compares the disk and the list of the trash with what a copy has to leave behind. It
// returns what is on the disk.
//
// before is what was at the place, and fresh what has arrived, as readTree describes it. A file that
// had one of these names has to be in the trash, as the same thing of the disk, and the new one has its
// permissions. more are other versions that have to be there too, by the names that they had.
// Everything else stays as it was.
func (p *place) wantVersions(id string, before, fresh tree, more map[string][]string) tree {
	p.t.Helper()
	now := inventory(p.t, p.root)
	got, want := now.withoutTrash(), before.withoutTrash()
	there, named, trashes := map[string][]string{}, map[string]bool{}, map[string]string{}
	for _, entry := range p.trash() {
		at, place := onDisk(entry.Path), onDisk(entry.Place)
		text, ok := now[place]
		if !ok || named[place] {
			p.t.Errorf("nothing is at the place, or it is twice in the list: %s", inJSON(entry))
		}
		named[place] = true
		if entry.Transfer != id {
			continue
		}
		folder := folderOf(at)
		if trashes[folder] == "" {
			trashes[folder] = p.trashOf(folder, id)
		}
		if !entry.Replaced || entry.Restoring || entry.Unclear || entry.Problem != nil || path.Dir(place) != trashes[folder] ||
			entry.Kind == nil || *entry.Kind != wire.File || entry.Size == nil || !strings.Contains(text, fmt.Sprintf(" %d ", *entry.Size)) {
			p.t.Errorf("an old version, which is %q: %s", text, inJSON(entry))
		}
		there[at] = append(there[at], text)
		delete(got, place)
	}
	for name, text := range now {
		if strings.Contains("/"+name, "/.filebridge-trash/") && !isFolder(text) && !named[name] {
			p.t.Errorf("no list names %q", name)
		}
	}

	old := map[string][]string{}
	for name, versions := range more {
		old[name] = slices.Clone(versions)
	}
	for name, text := range fresh {
		at := strings.TrimSuffix(name, "/")
		if _, ok := want[at]; at != name && !ok {
			want[at] = newFolder
		} else if at != name {
			continue
		} else {
			rights := ""
			if ok {
				old[at] = append(old[at], want[at])
				rights, _, _ = strings.Cut(want[at], " ")
			}
			want[at] = rights + " " + text
			// The mode, "number", the number, the hash, the size, the second, "changed" and the time.
			if parts := strings.Fields(got[at]); len(parts) == 8 {
				if ok {
					rights = parts[0]
				}
				got[at] = rights + " " + strings.Join(parts[3:6], " ")
			}
		}
		for {
			at = path.Dir(at)
			if _, ok := want[at]; ok || at == "." {
				want.anyTime(at)
				break
			}
			want[at] = newFolder
		}
	}
	for name, text := range want {
		if text == newFolder && isFolder(got[name]) {
			got[name] = newFolder
		} else if isFolder(text) && !strings.Contains(text, changedAt) {
			got.anyTime(name)
		}
	}
	compareTrees(p.t, "the target", got, want)
	all := func(versions map[string][]string) tree {
		text := tree{}
		for name, some := range versions {
			slices.Sort(some)
			text[name] = strings.Join(some, "\n")
		}
		return text
	}
	compareTrees(p.t, "the old versions in the trash", all(there), all(old))
	return now
}

// Every file of a folder gets its new version, whatever the old one was, and the old one is in the
// trash, as it was. What only the target has stays.
func TestReplaceAFolder(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		docs := source.disk("docs")
		makeTree(t, docs, 40, 1<<20)
		if nfc := "caf\u00e9"; keepsApart(t, nfc, "cafe\u0301") {
			// Two files with one name in two forms are a question of their own.
			if err := errors.Join(plain.Remove(filepath.Join(docs, nfc+".txt")), plain.RemoveAll(filepath.Join(docs, nfc))); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range strangeNames {
			put(t, docs, map[string]string{name: fmt.Sprintf("this is %q", name)})
		}
		put(t, docs, map[string]string{"report.txt": "the new report"})
		files := readTree(t, docs)

		// Some of them are new, and all others have an older version, a few of them with a later time.
		modes, olds := []fs.FileMode{0o600, 0o644, 0o640, 0o755, 0o400, 0o664, 0o711}, int64(0)
		for i, name := range slices.Sorted(maps.Keys(files)) {
			if strings.HasSuffix(name, "/") || i%6 == 5 && name != "report.txt" {
				continue
			}
			full, changed := p.disk("docs/"+name), past.Add(time.Duration(i)*time.Hour)
			err := errors.Join(
				plain.MkdirAll(filepath.Dir(full), 0o700),
				plain.WriteFile(full, fmt.Appendf(nil, "the old version of %q", name), 0o600),
				plain.Chmod(full, modes[i%len(modes)]),
				plain.Chtimes(full, changed, changed),
			)
			if err != nil {
				t.Fatal(err)
			}
			olds++
		}
		put(t, p.root, map[string]string{
			"docs/only here.txt": "of the target", "docs/only here/deep/too.txt": "of the target too", "docs/none here/": "",
			"docs/a link": "-> only here.txt", "docs/a way": "-> ../elsewhere", "elsewhere/x.txt": "x", "bystander.txt": "nobody has asked for this",
		})
		before, first := inventory(t, source.root), inventory(t, p.root)

		id := p.copy(wire.Replace, p.at(""), source.at("docs"))
		tr := p.ended(id, wire.FileCounts{Total: files.files(), Done: files.files(), Replaced: olds})
		if tr.OnConflict != wire.Replace || tr.Bytes.Done != tr.Bytes.Total || len(tr.Warnings) != 0 {
			t.Errorf("%s, %q, %+v", summary(tr), tr.OnConflict, tr.Bytes)
		}
		now := p.wantVersions(id, first, files.under("docs"), nil)
		for _, item := range p.items(id, "") {
			if item.State != wire.ItemDone || item.Verified == "" || item.Attempts != 0 || item.Target == nil || *item.Target != p.at(item.Source.Path) {
				t.Errorf("%s", inJSON(item))
			}
		}
		report := ""
		for _, entry := range p.trash() {
			if entry.Path != "docs/report.txt" {
				continue
			}
			report = entry.ID
			if want := p.trashOf("docs", id) + "/report.txt"; entry.Place != want {
				t.Errorf("the old version of %q is at %q, want %q", entry.Path, entry.Place, want)
			}
		}

		// It does not matter that the files look the same.
		again := p.copy(wire.Replace, p.at(""), source.at("docs"))
		p.ended(again, wire.FileCounts{Total: files.files(), Done: files.files(), Replaced: files.files()})
		p.wantVersions(again, now, files.under("docs"), nil)
		wantInventory(t, source.root, before)

		// An old version can come back, beside the new one. The copy as a whole cannot be undone.
		wantCode(t, p.do(http.MethodPost, "/v1/transfers/"+id+"/restore", nil, nil), wire.CodeBadRequest)
		back, err := p.restoreEntries(report)
		if err != nil {
			t.Fatal(err)
		}
		p.wholeWithWarnings(back.ID, 1)
		now = inventory(t, p.root)
		if got, want := now["docs/report (2).txt"], first["docs/report.txt"]; got != want {
			t.Errorf("back is %q, want %q", got, want)
		}
		if text := readFile(t, p.disk("docs/report.txt")); text != "the new report" {
			t.Errorf("the new version has %q", text)
		}
		for _, entry := range p.trash() {
			if entry.ID == report {
				t.Errorf("it is back, but still in the list: %s", inJSON(entry))
			}
		}
	})
}

// Old versions and deleted things lie side by side in the trash. Whoever empties one of the two lists keeps what is
// in the other one.
func TestEmptyOneOfTheTwoLists(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		for _, order := range [][]string{{"--replaced", "--deleted"}, {"--deleted", "--replaced"}} {
			put(t, source.root, map[string]string{"docs/a.txt": "new a", "docs/b.txt": "new b", "docs/sub/c.txt": "new c"})
			put(t, p.root, map[string]string{
				"docs/a.txt": "old a", "docs/b.txt": "old b", "docs/sub/c.txt": "old c", "docs/gone.txt": "deleted", "docs/sub/gone too.txt": "deleted too", "docs/stays.txt": "stays",
			})
			want := readTree(t, source.disk("docs"))
			want["stays.txt"] = readTree(t, p.disk("docs"))["stays.txt"]
			p.ended(p.copy(wire.Replace, p.at(""), source.at("docs")), wire.FileCounts{Total: 3, Done: 3, Replaced: 3})
			p.deletedNow("docs/gone.txt", "docs/sub/gone too.txt")
			lists := map[string]map[string]string{"--replaced": {}, "--deleted": {}} // the contents by the places on the disk
			for _, entry := range p.trash() {
				list := "--deleted"
				if entry.Replaced {
					list = "--replaced"
				}
				lists[list][entry.Place] = readFile(t, p.disk(entry.Place))
			}
			if len(lists["--replaced"]) != 3 || len(lists["--deleted"]) != 2 {
				t.Fatalf("the lists are %q", lists)
			}
			for i, list := range order {
				if out, errOut, code := p.run("", "trash", "empty", p.connection, list, "--yes"); code != 0 {
					t.Errorf("%s: code %d, %s%s", list, code, out, errOut)
				}
				for place := range lists[list] {
					if _, err := plain.Lstat(p.disk(place)); !os.IsNotExist(err) {
						t.Errorf("%s: %s is still there: %v", list, place, err)
					}
				}
				other := map[string]string{}
				if i == 0 {
					other = lists[order[1]]
				}
				left := map[string]string{}
				for _, entry := range p.trash() {
					left[entry.Place] = readFile(t, p.disk(entry.Place))
				}
				compareTrees(t, "after "+list+", the trash", left, other)
			}
			p.awaitGone("docs/.filebridge-trash")
			p.awaitGone("docs/sub/.filebridge-trash")
			compareTrees(t, "the folder", readTree(t, p.disk("docs")), want)
		}
	})
}

// The new file has the rights of the old one, except those that let a program act as its owner.
func TestPermissionsOfReplacedFiles(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		owner := func(name string) (group uint32, mode fs.FileMode) {
			info, err := plain.Lstat(p.disk(name))
			if err != nil {
				t.Fatal(err)
			}
			return info.Sys().(*syscall.Stat_t).Gid, info.Mode()
		}
		modes := map[string]fs.FileMode{
			"private.txt": 0o600, "public.txt": 0o644, "to read.txt": 0o444, "for the group.txt": 0o660, "tool.sh": 0o755,
			"as its owner.sh": fs.ModeSetuid | 0o755, "as its group.sh": fs.ModeSetgid | 0o755, "for all.txt": 0o666,
		}
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		others := 0
		for name, mode := range modes {
			put(t, p.root, map[string]string{name: "old"})
			put(t, source.root, map[string]string{name: "a new version"})
			if err := plain.Chmod(source.disk(name), 0o604); err != nil { // those of the source do not matter
				t.Fatal(err)
			}
			mine, _ := owner(name)
			for _, group := range groups {
				if uint32(group) != mine && os.Chown(plain.at(p.disk(name)), -1, group) == nil {
					others++
					break
				}
			}
			// After the group, because a change of that takes the special bits away.
			if err := plain.Chmod(p.disk(name), mode); err != nil {
				t.Fatal(err)
			}
		}
		if others == 0 {
			t.Log("this user has only one group, so nobody sees whether a file keeps its group")
		}
		type rights struct {
			group uint32
			mode  fs.FileMode
		}
		want := map[string]rights{}
		for name := range modes {
			group, mode := owner(name)
			want[name] = rights{group, mode.Perm()}
		}
		var sources []wire.Location
		for name := range modes {
			sources = append(sources, source.at(name))
		}
		count := int64(len(modes))
		p.ended(p.copy(wire.Replace, p.at(""), sources...), wire.FileCounts{Total: count, Done: count, Replaced: count})
		for name, want := range want {
			if group, mode := owner(name); (rights{group, mode}) != want {
				t.Errorf("%s has the group %d and the rights %v, want %d and %v", name, group, mode, want.group, want.mode)
			}
			if text := readFile(t, p.disk(name)); text != "a new version" {
				t.Errorf("%s has %q", name, text)
			}
		}
	})
}

// side is a file at the source or at the target of an update.
type side struct {
	text string
	time time.Time
}

// What becomes of a file in an update.
const (
	copied    = "copied"
	replaced  = "replaced"
	unchanged = "unchanged"
	skipped   = "skipped"
	leftOut   = "not in the source"
)

// After a first copy, files are changed on both sides in 18 ways, and an update copies exactly those
// that have a later version at the source.
func TestUpdateCopiesWhatWasChanged(t *testing.T) {
	t.Parallel()
	first := &side{"as it was", past}
	gone := &side{}
	later, muchLater, earlier := past.Add(26*time.Hour+time.Second), past.Add(100*time.Hour), past.Add(-26*time.Hour)
	longAgo := time.Date(1973, 3, 3, 3, 3, 3, 0, time.UTC)
	ways := map[string][2]string{
		"on this computer": {"disk", "disk"}, "to a server": {"disk", "SFTP"}, "from a server": {"SFTP", "disk"}, "between servers": {"SFTP", "OpenSSH"},
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Servers show only full seconds.
			aMomentLater := unchanged
			if way == [2]string{"disk", "disk"} {
				aMomentLater = replaced
			}
			changes := []struct {
				name                  string
				first, source, target *side // nil for the file as it was
				want                  string
			}{
				{"another time with the same content", nil, &side{first.text, later}, nil, replaced},
				{"another content of the same size", nil, &side{"As it is.", later}, nil, replaced},
				{"a longer text", nil, &side{"as it is, with more to read", later}, nil, replaced},
				{"a shorter text", nil, &side{"it", later}, nil, replaced},
				{"nothing in it any more", nil, &side{"", later}, nil, replaced},
				{"another size with the same time", nil, &side{"as it is, with more to read", past}, nil, replaced},
				{"another content with the same size and time", nil, &side{"As it is.", past}, nil, unchanged},
				{"an older file", nil, &side{"from a backup", earlier}, nil, skipped},
				{"an older file of the same size", nil, &side{"As it WAS", earlier}, nil, skipped},
				{"changed at the target", nil, nil, &side{"changed over there", later}, skipped},
				{"changed on both sides, the source later", nil, &side{"changed here", muchLater}, &side{"changed over there", later}, replaced},
				{"changed on both sides, the target later", nil, &side{"changed here", later}, &side{"changed over there", muchLater}, skipped},
				{"a time long ago", &side{"as it was", longAgo}, &side{"As it is.", longAgo.AddDate(2, 0, 0)}, nil, replaced},
				{"a moment later", nil, &side{"As it is.", past.Add(400 * time.Millisecond)}, nil, aMomentLater},
				{"new at the source", gone, &side{"new", earlier}, nil, copied},
				{"gone at the target", nil, nil, gone, copied},
				{"gone at the source", nil, gone, nil, leftOut},
				{"other rights", nil, nil, nil, unchanged},
				// Not one of the 18, but most files are like that.
				{"nothing", nil, nil, nil, unchanged},
				{"nothing, long ago", &side{"as it was", longAgo}, nil, nil, unchanged},
				{"a folder/with nothing new", nil, nil, nil, unchanged},
			}

			e := start(t)
			connect := func(kind string) *place {
				switch kind {
				case "disk":
					return onThisComputer(e, t.TempDir())
				case "SFTP":
					return overSFTP(e, t.TempDir(), "")
				}
				return overSFTP(e, t.TempDir(), openSSH())
			}
			from, to := connect(way[0]), connect(way[1])
			set := func(p *place, name string, now *side) {
				t.Helper()
				full := p.disk("docs/" + name)
				err := plain.MkdirAll(filepath.Dir(full), 0o700)
				switch now {
				case nil:
				case gone:
					if err = plain.Remove(full); os.IsNotExist(err) {
						err = nil // it was never there
					}
				default:
					err = errors.Join(err, plain.WriteFile(full, []byte(now.text), 0o600), plain.Chtimes(full, now.time, now.time))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			update := func(want wire.FileCounts) (id string, warnings string) {
				t.Helper()
				id = e.copy(wire.Update, to.at(""), from.at("docs"))
				return id, strings.Join(e.ended(id, want).Warnings, "\n")
			}

			for _, c := range changes {
				if c.first == nil {
					c.first = first
				}
				set(from, c.name, c.first)
			}
			all := readTree(t, from.root)
			_, warnings := update(wire.FileCounts{Total: all.files(), Done: all.files()})
			wantTree(t, to.root, all)
			before := inventory(t, to.root)
			_, more := update(wire.FileCounts{Unchanged: all.files()})
			to.want(before)
			if warnings+more != "" {
				t.Errorf("there are warnings: %q, %q", warnings, more)
			}

			for _, c := range changes {
				set(from, c.name, c.source)
				set(to, c.name, c.target)
			}
			if err := plain.Chmod(from.disk("docs/other rights"), 0o755); err != nil {
				t.Fatal(err)
			}
			atSource := inventory(t, from.root)
			all, before = readTree(t, from.root), inventory(t, to.root)
			fresh, states, counts := tree{}, map[string]string{}, map[string]int64{}
			for _, c := range changes {
				counts[c.want]++
				name := "docs/" + c.name
				switch c.want {
				case copied, replaced:
					fresh[name], states[name] = all[name], string(wire.ItemDone)
				case skipped:
					states[name] = string(wire.ItemSkipped)
				}
			}
			done := counts[copied] + counts[replaced]
			id, warnings := update(wire.FileCounts{Total: done + counts[skipped], Done: done, Skipped: counts[skipped],
				Replaced: counts[replaced], Unchanged: counts[unchanged]})
			if !strings.Contains(warnings, fmt.Sprint(counts[skipped])) {
				t.Errorf("nobody says that %d files were left out: %q", counts[skipped], warnings)
			}
			got := map[string]string{} // files that were not changed are in no list
			for _, item := range e.items(id, "") {
				got[item.Source.Path] = string(item.State)
				if item.State == wire.ItemSkipped && (item.Error == nil || item.Error.Message == "") {
					t.Errorf("left out without a reason: %s", inJSON(item))
				}
			}
			compareTrees(t, "the list of files", got, states)
			before = to.wantVersions(id, before, fresh, nil)

			// Then there is nothing left to copy.
			update(wire.FileCounts{Total: counts[skipped], Skipped: counts[skipped], Unchanged: all.files() - counts[skipped]})
			to.want(before)
			wantInventory(t, from.root, atSource)
		})
	}
}

const (
	setstatPacket  = 9
	fsetstatPacket = 10
	timesFlag      = 8 // of the attributes: the times follow
)

// changeTimes gives a request that sets the time of a file the time that this server keeps, or takes
// the time out of it. rclone sends no other attributes along with it.
func changeTimes(packet []byte, keeps func(second uint32) (uint32, bool)) []byte {
	if packet[4] != setstatPacket && packet[4] != fsetstatPacket || len(packet) < 13 {
		return packet
	}
	flags := 13 + int(binary.BigEndian.Uint32(packet[9:])) // after the path or the handle
	if len(packet) != flags+12 || binary.BigEndian.Uint32(packet[flags:]) != timesFlag {
		return packet
	}
	times := packet[flags+4:] // of the last access and of the last change
	second, ok := keeps(binary.BigEndian.Uint32(times[4:]))
	if ok {
		binary.BigEndian.PutUint32(times[4:], second)
		return packet
	}
	packet = packet[:flags+4]
	binary.BigEndian.PutUint32(packet[flags:], 0)
	binary.BigEndian.PutUint32(packet, uint32(len(packet)-4))
	return packet
}

// Some servers answer that they have set the time of a file, and have not. Then nobody can tell which
// version is the later one.
func TestUpdateWhereNoTimesAreKept(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		p.server.keepTimes(func(uint32) (uint32, bool) { return 0, false })
		source := onThisComputer(p.engine, t.TempDir())
		put(t, p.root, map[string]string{"docs/a.txt": "old", "docs/sub/b.txt": "old", "docs/same.txt": "the same"})
		put(t, source.root, map[string]string{"docs/a.txt": "a new version", "docs/sub/b.txt": "new", "docs/same.txt": "the same", "docs/free.txt": "free"})
		later := past.Add(time.Hour)
		if err := errors.Join(plain.Chtimes(source.disk("docs/a.txt"), later, later), plain.Chtimes(source.disk("docs/sub/b.txt"), later, later)); err != nil {
			t.Fatal(err)
		}
		before := inventory(t, p.root)
		before.anyTime("docs")
		id := p.copy(wire.Update, p.at(""), source.at("docs"))
		tr := p.ended(id, wire.FileCounts{Total: 4, Done: 1, Skipped: 3})
		if len(tr.Warnings) == 0 {
			t.Error("nobody says that an update is not possible there")
		}
		for _, item := range p.items(id, wire.ItemSkipped) {
			if item.Error == nil || item.Error.Message == "" {
				t.Errorf("no reason: %s", inJSON(item))
			}
		}
		now := inventory(t, p.root)
		if info, err := plain.Stat(p.disk("docs/free.txt")); err != nil || info.ModTime().Year() == past.Year() {
			t.Fatalf("this server keeps times, so this test proves nothing: %v, %v", info, err)
		}
		if text := readFile(t, p.disk("docs/free.txt")); text != "free" {
			t.Errorf("the new file has %q", text)
		}
		before["docs/free.txt"] = now["docs/free.txt"]
		p.wantVersions(id, before, nil, nil)

		// Whoever wants the new versions all the same can have them.
		p.ended(p.copy(wire.Replace, p.at(""), source.at("docs")), wire.FileCounts{Total: 4, Done: 4, Replaced: 4})
		for name, text := range map[string]string{"docs/a.txt": "a new version", "docs/sub/b.txt": "new"} {
			if got := readFile(t, p.disk(name)); got != text {
				t.Errorf("%s has %q", name, got)
			}
		}
		if n := len(p.trash()); n != 4 {
			t.Errorf("there are %d old versions in the trash", n)
		}
	})
}

// Old file systems keep only every other second. A file that was copied there is not another version of
// itself.
func TestUpdateWhereTimesAreNotExact(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		p.server.keepTimes(func(second uint32) (uint32, bool) { return second &^ 1, true })
		source := onThisComputer(p.engine, t.TempDir())
		const files = 8
		set := func(i int, text string, changed time.Time) {
			t.Helper()
			name := fmt.Sprintf("docs/%d.txt", i)
			put(t, source.root, map[string]string{name: text})
			if err := plain.Chtimes(source.disk(name), changed, changed); err != nil {
				t.Fatal(err)
			}
		}
		for i := range files {
			set(i, "as it was", past.Add(time.Duration(i)*700*time.Millisecond))
		}
		p.ended(p.copy(wire.Update, p.at(""), source.at("docs")), wire.FileCounts{Total: files, Done: files})
		if info, err := plain.Stat(p.disk("docs/0.txt")); err != nil || info.ModTime().Unix() != past.Unix()&^1 || past.Unix()%2 == 0 {
			t.Fatalf("this server keeps exact times, so this test proves nothing: %v, %v", info, err)
		}
		before := inventory(t, p.root)
		p.ended(p.copy(wire.Update, p.at(""), source.at("docs")), wire.FileCounts{Unchanged: files})
		p.want(before)

		set(0, "As it is.", past.Add(3*time.Second))
		p.ended(p.copy(wire.Update, p.at(""), source.at("docs")), wire.FileCounts{Total: 1, Done: 1, Replaced: 1, Unchanged: files - 1})
		if text := readFile(t, p.disk("docs/0.txt")); text != "As it is." {
			t.Errorf("the new version has %q", text)
		}
	})
}

// A server keeps whole seconds, and this computer keeps more. Files that come back from there are still the same,
// and what was changed here meanwhile stays.
func TestUpdateComesBack(t *testing.T) {
	t.Parallel()
	overEverySFTP(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		set := func(name, text string, changed time.Time) {
			t.Helper()
			put(t, source.root, map[string]string{"docs/" + name: text})
			if err := plain.Chtimes(source.disk("docs/"+name), changed, changed); err != nil {
				t.Fatal(err)
			}
		}
		for i, name := range []string{"a", "b", "c", "d"} {
			set(name, "as it was", past.Add(time.Duration(i)*333*time.Millisecond))
		}
		p.ended(p.copy(wire.Update, p.at(""), source.at("docs")), wire.FileCounts{Total: 4, Done: 4})
		if info, err := plain.Stat(p.disk("docs/b")); err != nil || info.ModTime().Nanosecond() != 0 {
			t.Fatalf("this server keeps exact times, so this test proves nothing: %v, %v", info, err)
		}
		before := inventory(t, source.root)
		p.ended(p.copy(wire.Update, source.at(""), p.at("docs")), wire.FileCounts{Unchanged: 4})
		source.want(before)

		set("d", "As it is.", past.Add(time.Hour))
		before = inventory(t, source.root)
		p.ended(p.copy(wire.Update, source.at(""), p.at("docs")), wire.FileCounts{Total: 1, Skipped: 1, Unchanged: 3})
		source.want(before)
	})
}

// Whatever is no file keeps its name, also if a file with the same name comes.
func TestOnlyFilesAreReplaced(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		source := onThisComputer(p.engine, t.TempDir())
		names := []string{"a file", "a folder", "an empty folder", "a link to a file", "a link to a folder", "a link with its whole path", "a dead link", "a pipe"}
		put(t, p.root, map[string]string{"precious.txt": "not to be touched", "other/x.txt": "x"})
		for _, rule := range []string{wire.Replace, wire.Update} {
			docs := rule + "/docs/"
			put(t, p.root, map[string]string{
				docs + "a file": "old", docs + "a folder/inside.txt": "inside", docs + "an empty folder/": "",
				docs + "a link to a file": "-> ../../precious.txt", docs + "a link to a folder": "-> ../../other",
				docs + "a link with its whole path": "-> " + p.disk("precious.txt"), docs + "a dead link": "-> nowhere",
			})
			if err := plain.Mkfifo(p.disk(docs+"a pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range names {
			put(t, source.root, map[string]string{"docs/" + name: "a new version of " + name})
			later := past.Add(time.Hour)
			if err := plain.Chtimes(source.disk("docs/"+name), later, later); err != nil {
				t.Fatal(err)
			}
		}
		files := readTree(t, source.root)
		for _, rule := range []string{wire.Replace, wire.Update} {
			before := inventory(t, p.root)
			before.anyTime(rule) // the marker of the transfer comes and goes there
			id := p.copy(rule, p.at(rule), source.at("docs"))
			tr, fresh := p.finished(id), tree{rule + "/docs/a file": files["docs/a file"]}
			if tr.Files.Total != int64(len(names)) || tr.Files.Replaced != 1 || tr.Files.Failed != 0 {
				t.Errorf("%s: %s", rule, summary(tr))
			}
			for _, item := range p.items(id, "") {
				name := path.Base(item.Source.Path)
				switch {
				case name == "a file" && item.State == wire.ItemDone:
				case name != "a file" && item.State == wire.ItemSkipped && item.Error != nil:
				case p.remote && (name == "a dead link" || name == "a pipe") && item.State == wire.ItemDone && path.Base(item.Target.Path) != name:
					// A server does not show these two, so the name seems to be free until the last moment.
					fresh[item.Target.Path] = files["docs/"+name]
				default:
					t.Errorf("%s, %s: %s", rule, name, inJSON(item))
				}
			}
			p.wantVersions(id, before, fresh, nil)
		}
	})
}

// A folder can have many paths. A file that is copied to where it already is stays the same thing.
func TestAFileIsNotReplacedByItself(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"docs/a.txt": "the only one", "docs/sub/b.txt": "another one", "way": "-> docs", "deep/way": "-> ../docs", "links/a.txt": "-> ../docs/a.txt",
		})
		before := inventory(t, p.root)
		before.anyTime("docs")
		before.anyTime("docs/sub")
		inside := p.inside("docs")
		disk := onThisComputer(p.engine, p.root) // also the way around the server
		for _, rule := range []string{wire.Replace, wire.Update} {
			for name, way := range map[string][2]wire.Location{
				"a file to its own folder":            {p.at("docs/a.txt"), p.at("docs")},
				"a folder to where it is":             {p.at("docs"), p.at("")},
				"a file through a link":               {p.at("way/a.txt"), p.at("docs")},
				"a file to a link":                    {p.at("docs/a.txt"), p.at("way")},
				"from one link to another":            {p.at("deep/way/a.txt"), p.at("way")},
				"a file through another connection":   {disk.at("docs/a.txt"), p.at("docs")},
				"a folder through another connection": {disk.at("docs"), p.at("")},
				"a folder to another connection":      {p.at("docs"), disk.at("")},
				"a file from a connection inside":     {inside.at("a.txt"), p.at("docs")},
				"a file to a connection inside":       {p.at("docs/a.txt"), inside.at("")},
				"another connection and a link":       {disk.at("way/a.txt"), inside.at("")},
			} {
				id := p.copy(rule, way[1], way[0])
				tr := p.finished(id)
				if tr.Files.Done != 0 || tr.Files.Failed != 0 || rule == wire.Replace && (tr.Files.Skipped == 0 || tr.Files.Skipped != tr.Files.Total) {
					t.Errorf("%s, %s: %s", rule, name, summary(tr))
				}
				for _, item := range p.items(id, "") {
					if item.Error == nil {
						t.Errorf("%s, %s: no reason: %s", rule, name, inJSON(item))
					}
				}
				p.wantVersions(id, before, nil, nil)
				if t.Failed() {
					t.Fatalf("stopped after %s, %s, because the rest would only be a consequence", rule, name)
				}
			}
		}
		if !p.remote {
			return // here, a link is not copied
		}
		// A server does not say that it is a link. The original can be in the trash then, but it is not lost.
		p.finished(p.copy(wire.Replace, p.at("docs"), p.at("links/a.txt")))
		if text := readFile(t, p.disk("docs/a.txt")); text != "the only one" {
			t.Errorf("the file has %q", text)
		}
		found := 0
		for _, text := range inventory(t, p.root) {
			if text == before["docs/a.txt"] {
				found++
			}
		}
		if found != 1 {
			t.Errorf("the original is at %d places", found)
		}
	})
}

// Two sources can have files with one name. The first one gets it, also if there was nothing to do for it,
// and the second one is not put beside it, or every night would bring one more.
func TestTwoSourcesWithOneName(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{
			"there/a.txt": "old", "there/docs/x.txt": "old", "one/a.txt": "from the first", "one/docs/x.txt": "from the first",
			"two/a.txt": "from the second one", "two/docs/x.txt": "from the second one", "two/docs/y.txt": "from the second one",
		})
		later := past.Add(time.Hour)
		for i, folder := range []string{"one", "two"} {
			for name := range readTree(t, p.disk(folder)) {
				changed := later.Add(time.Duration(i) * time.Hour)
				if err := plain.Chtimes(p.disk(folder+"/"+name), changed, changed); err != nil {
					t.Fatal(err)
				}
			}
		}
		before, files := inventory(t, p.root), readTree(t, p.root)
		before.anyTime("there") // the marker of the transfer comes and goes there
		sources := []wire.Location{p.at("one/a.txt"), p.at("two/a.txt"), p.at("one/docs"), p.at("two/docs")}
		id := p.copy(wire.Replace, p.at("there"), sources...)
		p.ended(id, wire.FileCounts{Total: 5, Done: 3, Skipped: 2, Replaced: 2})
		now := p.wantVersions(id, before, tree{
			"there/a.txt": files["one/a.txt"], "there/docs/x.txt": files["one/docs/x.txt"], "there/docs/y.txt": files["two/docs/y.txt"],
		}, nil)
		p.ended(p.copy(wire.Update, p.at("there"), sources...), wire.FileCounts{Total: 2, Skipped: 2, Unchanged: 3})
		now.anyTime("there")
		p.want(now)
	})
}

// Two names that differ only in the case are one name on some disks, and two on others.
func TestReplaceANameInOtherLetters(t *testing.T) {
	t.Parallel()
	p := onThisComputer(start(t), t.TempDir())
	source := onThisComputer(p.engine, t.TempDir())
	put(t, source.root, map[string]string{"readme.txt": "a new version"})
	put(t, p.root, map[string]string{"README.txt": "old"})
	name, olds := "README.txt", int64(1) // whoever uses it still finds it
	if keepsApart(t, "a", "A") {
		name, olds = "readme.txt", 0
	}
	files, before := readTree(t, source.root), inventory(t, p.root)
	id := p.copy(wire.Replace, p.at(""), source.at("readme.txt"))
	p.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: olds})
	now := p.wantVersions(id, before, tree{name: files["readme.txt"]}, nil)
	id = p.copy(wire.Replace, p.at(""), source.at("readme.txt"))
	p.ended(id, wire.FileCounts{Total: 1, Done: 1, Replaced: 1})
	p.wantVersions(id, now, tree{name: files["readme.txt"]}, nil)
}

// What can never work is refused at once.
func TestReplacementsThatAreRefused(t *testing.T) {
	atEveryPlace(t, func(t *testing.T, p *place) {
		put(t, p.root, map[string]string{"docs/a.txt": "a", "docs/sub/b.txt": "b", "new/docs/a.txt": "new", "there/": ""})
		before := inventory(t, p.root)
		for _, rule := range []string{wire.Replace, wire.Update} {
			for what, n := range map[string]wire.NewTransfer{
				"a move":                     {Operation: wire.OperationMove, Sources: p.sources("docs/a.txt"), Target: p.to("there"), OnConflict: rule},
				"another name":               {Operation: wire.OperationMove, Sources: p.sources("docs/a.txt"), Target: p.to("docs"), Name: "b.txt", OnConflict: rule},
				"a delete":                   {Operation: wire.OperationDelete, Sources: p.sources("docs/a.txt"), OnConflict: rule},
				"into a trash":               {Sources: p.sources("docs/a.txt"), Target: p.to("there/.filebridge-trash"), OnConflict: rule},
				"into a folder of the trash": {Sources: p.sources("docs/a.txt"), Target: p.to(".filebridge-trash/2026-12-23_140322_k3v9qx2m7abc"), OnConflict: rule},
			} {
				if _, err := p.ask(n); wire.CodeOf(err) != wire.CodeBadRequest {
					t.Errorf("%s, %s: %v", rule, what, err)
				}
			}
			// The first source would replace the second one before that is copied, or afterwards.
			for _, sources := range [][]string{{"new/docs", "docs"}, {"new/docs", "docs/a.txt"}, {"docs/sub/b.txt", "new/docs"}} {
				p.refusedAtOnce(rule+" "+strings.Join(sources, ", "), wire.NewTransfer{Sources: p.sources(sources...), Target: p.to(""), OnConflict: rule}, "sources")
			}
		}
		var all []wire.Transfer
		if err := p.do(http.MethodGet, "/v1/transfers", nil, &all); err != nil || len(all) != 0 {
			t.Errorf("the list has %d transfers, %v", len(all), err)
		}
		p.want(before)
	})
}

// A copy that replaces files takes away what has the names of its things. Nobody else may work there,
// and it does not begin where somebody else works, in whatever order they come.
func TestReplacementsInTheWayOfOthers(t *testing.T) {
	t.Parallel()
	p := overSFTP(start(t), t.TempDir(), "")
	put(t, p.root, map[string]string{
		"top/docs/a/x.txt": "x", "top/docs/a/gone.txt": "gone", "top/docs2/y.txt": "y", "new/docs/a/x.txt": "new", "new/x.txt": "new", "new/y.txt": "new",
		"others/docs/z.txt": "z", "others/x.txt": "x", "other/z.txt": "z", "target/": "",
	})
	p.deletedNow("top/docs/a/gone.txt")
	gone := p.trash()[0].ID
	p.server.setAway(true)

	type asking func() (wire.Transfer, error)
	copies := func(rule, from, to string) asking {
		return func() (wire.Transfer, error) {
			return p.ask(wire.NewTransfer{Sources: p.sources(from), Target: p.to(to), OnConflict: rule})
		}
	}
	moves := func(from, to string) asking {
		return func() (wire.Transfer, error) {
			return p.ask(wire.NewTransfer{Operation: wire.OperationMove, Sources: p.sources(from), Target: p.to(to)})
		}
	}
	renames := func(from, name string) asking {
		return func() (wire.Transfer, error) { return p.ask(p.renaming(p.sources(from)[0], name)) }
	}
	deletes := func(at string) asking {
		return func() (wire.Transfer, error) {
			return p.ask(wire.NewTransfer{Operation: wire.OperationDelete, Sources: p.sources(at)})
		}
	}
	restores := func() (wire.Transfer, error) { return p.restoreEntries(gone) }
	for _, rule := range []string{wire.Replace, wire.Update} {
		for _, test := range []struct {
			name     string
			one, two asking
			together bool
		}{
			{"the same copy twice", copies(rule, "new/docs", "top"), copies(rule, "new/docs", "top"), false},
			{"another copy to the same place", copies(rule, "new/docs", "top"), copies(rule, "others/docs", "top"), false},
			{"the other rule", copies(wire.Replace, "new/docs", "top"), copies(wire.Update, "others/docs", "top"), false},
			{"a file below", copies(rule, "new/docs", "top"), copies(rule, "new/x.txt", "top/docs/a"), false},
			{"the same file", copies(rule, "new/x.txt", "top/docs/a"), copies(rule, "others/x.txt", "top/docs/a"), false},
			{"a plain copy into it", copies(rule, "new/docs", "top"), copies("", "other/z.txt", "top/docs"), false},
			{"a copy from there", copies(rule, "new/docs", "top"), copies("", "top/docs", "target"), false},
			{"a copy from below", copies(rule, "new/docs", "top"), copies("", "top/docs/a/x.txt", "target"), false},
			{"a copy from above", copies(rule, "new/docs", "top"), copies("", "top", "target"), false},
			{"a move from there", copies(rule, "new/docs", "top"), moves("top/docs/a", "target"), false},
			{"a move into it", copies(rule, "new/docs", "top"), moves("other/z.txt", "top/docs"), false},
			{"another name for it", copies(rule, "new/docs", "top"), renames("top/docs", "papers"), false},
			{"another name for the folder above", copies(rule, "new/docs", "top"), renames("top", "tip"), false},
			{"a delete of it", copies(rule, "new/docs", "top"), deletes("top/docs"), false},
			{"a delete below", copies(rule, "new/docs", "top"), deletes("top/docs/a/x.txt"), false},
			{"a delete above", copies(rule, "new/docs", "top"), deletes("top"), false},
			{"a delete of the source", copies(rule, "new/docs", "top"), deletes("new"), false},
			{"a thing that comes back", copies(rule, "new/docs", "top"), restores, false},
			{"a name that begins in the same way", copies(rule, "new/docs", "top"), deletes("top/docs2"), true},
			{"another file in the same folder", copies(rule, "new/x.txt", "top/docs/a"), copies(rule, "new/y.txt", "top/docs/a"), true},
			{"a copy from the same source", copies(rule, "new/docs", "top"), copies("", "new/docs", "target"), true},
			{"another folder", copies(rule, "new/docs", "top"), copies(rule, "others/x.txt", "target"), true},
		} {
			// Each rule takes one of the two orders.
			one, two := test.one, test.two
			if rule == wire.Update {
				one, two = two, one
			}
			first, err := one()
			if err != nil {
				t.Errorf("%s, %s: the first one is refused: %v", rule, test.name, err)
				continue
			}
			second, err := two()
			if test.together {
				if err != nil {
					t.Errorf("%s, %s: %v", rule, test.name, err)
				} else {
					p.transfer(http.MethodPost, second.ID, "/cancel")
				}
			} else if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != first.ID {
				t.Errorf("%s, %s: the answer names %+v, not %s", rule, test.name, e.Details, first.ID)
			} else {
				p.transfer(http.MethodPost, first.ID, "/pause")
				_, err = two()
				wantCode(t, err, wire.CodeInUse)
			}
			p.transfer(http.MethodPost, first.ID, "/cancel")
			if second, err = two(); err != nil {
				t.Errorf("%s, %s, after the first one was cancelled: %v", rule, test.name, err)
				continue
			}
			p.transfer(http.MethodPost, second.ID, "/cancel")
		}
	}

	// Trying again what has failed counts like a new copy.
	p.server.setAway(false)
	failed := p.copy(wire.Replace, p.at("top/docs/a"), p.at("new/missing"))
	p.ended(failed, wire.FileCounts{Total: 1, Failed: 1})
	p.server.setAway(true)
	reading := p.copy("", p.at("target"), p.at("top/docs/a"))
	err := p.do(http.MethodPost, "/v1/transfers/"+failed+"/retry", nil, nil)
	if e := wantCode(t, err, wire.CodeInUse); e.Details == nil || e.Details.Transfer != reading {
		t.Errorf("trying again: the answer names %+v, not %s", e.Details, reading)
	}
}

// A file that has the name of one of the engine never takes its place, whatever way leads there.
func TestPlacesOfTheEngineAreNotReplaced(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, base, map[string]string{
		"real/engine/": "", "keys/": "", "way": "-> real", "free/key": "old", "new/key": "not the key", "new/state.db": "not the list", "new/engine.json": "{}",
		"new/connections.sealed": "nothing", "new/engine/state/state.db": "not the list", "new/engine/config/connections.sealed": "nothing", "new/engine/run/engine.json": "{}",
	})
	e := prepare(t, "FILEBRIDGE_HOME="+filepath.Join(base, "real", "engine"))
	if e.dirs, err = home.Resolve(filepath.Join(base, "real", "engine")); err != nil {
		t.Fatal(err)
	}
	e.keyFile = filepath.Join(base, "keys", "key")
	e.init()
	e.launch()
	p := onThisComputer(e, base)
	atKeys, atEngine := e.add("local", filepath.Join(base, "keys"), nil), e.add("local", filepath.Join(base, "way", "engine"), nil)
	places := func() tree {
		t.Helper()
		all := tree{}
		for _, name := range []string{"keys/key", "real/engine/state/state.db", "real/engine/config/connections.sealed", "real/engine/run/engine.json"} {
			info, err := plain.Lstat(p.disk(name))
			if err != nil {
				t.Fatalf("something of the engine is gone: %v", err)
			}
			all[name] = fmt.Sprint(info.Sys().(*syscall.Stat_t).Ino)
		}
		for _, folder := range []string{"keys", "real"} {
			err := plain.WalkDir(p.disk(folder), func(full string, _ fs.DirEntry, _ error) error { // the engine is at work there
				if name := filepath.Base(full); strings.Contains(name, "filebridge-trash") || strings.HasSuffix(name, ".partial") {
					all[full] = "should not be there"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return all
	}
	before, key := places(), readFile(t, e.keyFile)
	within := strings.TrimPrefix(base, "/") + "/"
	for _, rule := range []string{wire.Replace, wire.Update} {
		for _, way := range []struct {
			source string
			target wire.Location
		}{
			{"new/key", p.at("keys")},
			{"new/key", wire.Location{Connection: atKeys}},
			{"new/key", wire.Location{Connection: wire.LocalID, Path: within + "keys"}},
			{"new/state.db", p.at("real/engine/state")},
			{"new/state.db", p.at("way/engine/state")},
			{"new/state.db", wire.Location{Connection: atEngine, Path: "state"}},
			{"new/connections.sealed", p.at("real/engine/config")},
			{"new/engine.json", wire.Location{Connection: wire.LocalID, Path: within + "way/engine/run"}},
			{"new/engine", p.at("real")},
			{"new/engine", p.at("way")},
		} {
			tr, err := p.ask(wire.NewTransfer{Sources: p.sources(way.source), Target: &way.target, OnConflict: rule})
			if err == nil {
				tr = p.await(tr.ID, "at its end", hasStopped)
				p.transfer(http.MethodPost, tr.ID, "/cancel")
			} else if wire.CodeOf(err) == wire.CodeInternal {
				t.Errorf("%s to %q: %v", way.source, way.target.Path, err)
			}
			if tr.Files.Done != 0 {
				t.Errorf("%s to %q: %s", way.source, way.target.Path, summary(tr))
			}
			compareTrees(t, way.source+" to "+way.target.Path, places(), before)
			if text := readFile(t, e.keyFile); text != key {
				t.Fatal("the file with the key is another one")
			}
		}
	}
	p.ended(p.copy(wire.Replace, p.at("free"), p.at("new/key")), wire.FileCounts{Total: 1, Done: 1, Replaced: 1})
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Errorf("the engine ended with code %d", code)
	}
	e.launch()
	if _, err := p.list(p.connection, "new"); err != nil {
		t.Errorf("after a restart: %v", err)
	}
}
