package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func side(size int64) *wire.EntrySide {
	return &wire.EntrySide{Kind: wire.File, Size: &size, MTime: ptr(time.Date(2026, 3, 3, 12, 0, 0, 0, time.Local))}
}

// entriesOfAPlan has one entry of each kind, folder by folder as the engine has them. One has a name that would change the terminal.
func entriesOfAPlan() []wire.RunEntry {
	return []wire.RunEntry{
		{ID: "e_1", Path: "docs", Kind: wire.Folder, Group: "new", Step: "copy", To: "b", State: "open", Choice: "do", A: &wire.EntrySide{Kind: wire.Folder}},
		{ID: "e_4", Path: "evil\x1b]0;x\x07\u202e", Kind: wire.File, Group: "moved", Step: "move", From: "old\x1b[2J", To: "b", State: "open", Choice: "do", A: side(1), B: side(1)},
		{ID: "e_5", Path: "photos", Kind: wire.Folder, Group: "only_there", Step: "delete", To: "b", State: "open", Choice: "do", B: &wire.EntrySide{Kind: wire.Folder}, Files: 1200, Along: 4},
		{ID: "e_2", Path: "docs/a.txt", Kind: wire.File, Group: "new", Step: "copy", To: "b", State: "open", Choice: "do", A: side(2048)},
		{ID: "e_3", Path: "docs/b.txt", Kind: wire.File, Group: "changed", Step: "copy", To: "b", State: "open", Choice: "do", A: side(1), B: side(2)},
		{ID: "e_7", Path: "z/link", Kind: wire.File, Group: "left", Step: "none", State: "open", Choice: "nothing", A: side(1), Error: &wire.ErrorPayload{Code: wire.CodeNotCopied, Message: "it is a link\x07"}},
		{ID: "e_6", Path: "z/x.txt", Kind: wire.File, Group: "only_there", Step: "none", To: "b", State: "open", Choice: "leave", Choices: []string{"do", "leave"}, B: side(1)},
		{ID: "e_8", Path: "z/y.txt", Kind: wire.File, Group: "gone", Step: "none", To: "b", State: "open", Choice: "nothing", Choices: []string{"do", "leave"}, B: side(1),
			Error: &wire.ErrorPayload{Code: wire.CodeNotCopied, Message: "it can be the last copy of “new.txt”"}},
	}
}

func TestShowARun(t *testing.T) {
	plan := planned()
	plan.Notes = []string{"Nearly all files have a time that is one hour later.\x07"}
	plan.Groups = append(plan.Groups, wire.GroupCount{Group: "left", Files: 1})
	c := newComparison(t, plan)
	c.entries = entriesOfAPlan()
	r := c.run(t, "", "runs", "show", "r_1")
	for line := range strings.Lines(r.out) {
		if strings.ContainsAny(line, "\x1b\x07\u202e") {
			t.Errorf("a line can change the terminal: %q", line)
		}
	}
	plain := strings.Join(strings.Fields(r.out), " ")
	contains(t, "the plan", plain, "Original: "+onScreen("/srv/Documents")+" Target: c_nas:backup Began: 2026-12-31 10:00:00 r_1: the plan waits for an answer Documents: 12,411 files",
		`1 thing cannot be compared or copied: z/link: it is a link\x07`, `one hour later.\x07`,
		"GROUP STATE PATH DOCUMENTS BACKUP (NAS) WHAT HAPPENS",
		"new open docs/ a folder - copy", "new open docs/a.txt 2026-03-03 12:00:00, 2.05 kB - copy", "changed open docs/b.txt 2026-03-03 12:00:00, 1 B 2026-03-03 12:00:00, 2 B replace",
		"moved open "+map[bool]string{false: `evil\x1b]0;x\x07\u202e`, true: `evil␛]0;x␇\u202e`}[onWindows]+` 2026-03-03 12:00:00, 1 B 2026-03-03 12:00:00, 1 B rename, it was old\x1b[2J`, "only_there open photos/ - a folder delete, with 1,204 files in it",
		"only_there open z/x.txt - 2026-03-03 12:00:00, 1 B nothing, as you have said", "gone open z/y.txt - 2026-03-03 12:00:00, 1 B it can be the last copy of “new.txt”", `left open z/link 2026-03-03 12:00:00, 1 B - it is a link\x07`, "Go on with: "+c.home+" runs start r_1")
	if r.code != exitOK {
		t.Errorf("the exit code is %d", r.code)
	}

	r = c.run(t, "", "runs", "show", "r_1", "--group", "only_there")
	contains(t, "one group", r.out, "photos/", "z/x.txt", "!docs", "!Original", "!Go on")
	if r = c.run(t, "", "runs", "show", "r_1", "--group", "conflict"); r.out != "Nothing is in the group conflict.\n" {
		t.Errorf("an empty group: %+v", r)
	}
	if r = c.run(t, "", "runs", "show", "r_1", "--group", "goen"); r.code != exitError || !strings.Contains(r.errOut, `there is no group "goen"`) {
		t.Errorf("a group that does not exist: %+v", r)
	}

	// With --json, the answers of the engine follow each other.
	r = c.run(t, "", "runs", "show", "r_1", "--json")
	answers := json.NewDecoder(strings.NewReader(r.out))
	var run wire.Run
	if err := answers.Decode(&run); err != nil || run.ID != "r_1" {
		t.Errorf("got %+v, %v", run, err)
	}
	var entries []wire.RunEntry
	for answers.More() {
		var page wire.RunEntries
		if err := answers.Decode(&page); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, page.Entries...)
	}
	if len(entries) != len(c.entries) {
		t.Errorf("--json has %d entries", len(entries))
	}

	r = c.run(t, "", "runs", "Pictures")
	contains(t, "the runs", strings.Join(strings.Fields(r.out), " "), "RUN BEGAN BY STATE DONE FAILED TO COPY r_1 2026-12-31 10:00:00 you ready 0/1256 0 0 B", "!are not kept")
	c.isGone = true
	r = c.run(t, "", "runs", "Pictures")
	contains(t, "the runs that are left", r.out, "RUN", "\nOlder runs are not kept, but for those with something in the trash.\n")
}

// People say paths, and the engine wants ids. A folder without an entry of its own is about everything in it, and nothing is ever guessed.
func TestChoose(t *testing.T) {
	for args, want := range map[string]string{
		"--group only_there --leave": `{"group":"only_there","choice":"leave"}`,
		"docs/a.txt --never":         `{"ids":["e_2"],"choice":"never"}`,
		"docs --leave":               `{"ids":["e_1"],"choice":"leave"}`,
		"/docs/ --leave":             `{"ids":["e_1"],"choice":"leave"}`,
		"z photos --do":              `{"ids":["e_6","e_8","e_5"],"choice":"do"}`,
		"docs/b.txt --use first":     `{"ids":["e_3"],"choice":"a"}`,
		"docs/b.txt --use newer":     `{"ids":["e_3"],"choice":"newer"}`,
		"--group unclear --same":     `{"group":"unclear","choice":"same"}`,
		"--group unclear --both":     `{"group":"unclear","choice":"both"}`,
		"b.txt --do":                 "",
		"docs/a --do":                "",
		"docs/a.txt x --do":          "",
		"z --never":                  "",
	} {
		c := newComparison(t, planned())
		c.entries = entriesOfAPlan()
		r := c.run(t, "", append([]string{"runs", "choose", "r_1"}, strings.Fields(args)...)...)
		calls := c.called()
		if want == "" {
			if r.code != exitError || len(calls) != 0 || !strings.Contains(r.errOut, map[bool]string{true: `nothing in "z" can be answered with "never"`, false: "nothing in this plan has the path"}[args == "z --never"]) {
				t.Errorf("%s: %q, %+v", args, calls, r)
			}
			continue
		}
		if r.code != exitOK || !slices.Equal(calls, []string{"choose r_1 " + want}) || r.out != planText+"Go on with: "+c.home+" runs start r_1\n" {
			t.Errorf("%s: the engine has got %q, want %s; %+v", args, calls, want, r)
		}
	}

	// A plan can have a million entries. Nobody goes through all of them for a file that is not there.
	many := newComparison(t, planned())
	many.entries = []wire.RunEntry{{ID: "e_1", Path: "a.txt"}, {ID: "e_2", Path: "deep/b.txt"}}
	for range 100 {
		many.entries = append(many.entries, wire.RunEntry{ID: "e_3", Path: "deep/er/c.txt"})
	}
	many.run(t, "", "runs", "choose", "r_1", "none.txt", "--do")
	many.run(t, "", "runs", "choose", "r_1", "deep/none.txt", "--do")
	if asked := len(slices.DeleteFunc(slices.Clone(many.calls), func(call string) bool { return !strings.HasPrefix(call, "entries ") })); asked > 8 {
		t.Errorf("%d pages for two files that are not there", asked)
	}

	// A plan shows a path as its side writes it, also with the other form of a letter with an accent, and it can be typed in both.
	const composed, apart = "caf\u00e9", "cafe\u0301"
	for _, typed := range []string{composed + "/x.txt", apart + "/x.txt", composed, apart} {
		c := newComparison(t, planned())
		c.entries = []wire.RunEntry{{ID: "e_1", Path: "a.txt"}, {ID: "e_2", Path: apart + "/x.txt", Choices: []string{"do", "leave"}}}
		if r, calls := c.run(t, "", "runs", "choose", "r_1", typed, "--leave"), c.called(); r.code != exitOK || !slices.Equal(calls, []string{`choose r_1 {"ids":["e_2"],"choice":"leave"}`}) {
			t.Errorf("%+q: the engine has got %q, %+v", typed, calls, r)
		}
	}

	// If nothing is left to do, the answer still has to be written down, or the next run deletes what shall stay.
	idle := planned()
	idle.Steps.Total, idle.Groups = 0, []wire.GroupCount{{Group: "gone", To: "b", Files: 3, Undone: 3}, {Group: "only_there", To: "b"}}
	quiet := newComparison(t, planned())
	quiet.after = []wire.Run{idle}
	contains(t, "nothing is left to do", quiet.run(t, "", "runs", "choose", "r_1", "--group", "gone", "--leave").out, "3 files were deleted in Documents: they stay\n", "Folders without files are only in backup (NAS): they stay\n",
		"Nothing would be changed. Keep what you have said with: "+quiet.home+" runs start r_1\n", "!Go on with")

	// To read the files takes time, and the plan is another one afterwards.
	c := newComparison(t, planned())
	after := planned()
	after.Look.Equal = 12360
	c.after = []wire.Run{looking(), looking(), after}
	r := c.run(t, "", "runs", "choose", "r_1", "--group", "unclear", "--read")
	contains(t, "after the reading", r.out, "12,360 files are the same.\n")
	contains(t, "while it reads", r.errOut, "Comparing: ")
}

func TestStartARun(t *testing.T) {
	c := newComparison(t, planned())
	working := planned()
	working.State, working.Steps.Done = wire.RunWorking, 3
	waits := working
	waits.Reason = &wire.ErrorPayload{Code: wire.CodeInUse, Message: "“Other” is at work in the same folder, so this begins when that has ended."}
	c.after = []wire.Run{working, working, waits, ended(wire.ResultDone, 1256, 0)} // whoever asks for its parts takes a step too
	part := transferIn(wire.TransferActive, 4)
	part.Origin = wire.RunOrigin + "r_1"
	c.queue.set(part)
	r := c.run(t, "", "runs", "start", "r_1", "--accept", "many_deleted", "--hold", "went_back")
	if calls := c.called(); r.code != exitOK || !slices.Equal(calls, []string{`start r_1 {"seen":"r_1.7","accept":["many_deleted"],"hold":["went_back"]}`}) {
		t.Errorf("the engine has got %q, %+v", calls, r)
	}
	contains(t, "progress", r.errOut, "working, 3 of 1,256 steps done; now: 19%, 4 of 10 files copied", "waiting: “Other” is at work in the same folder", "done, 1,256 of 1,256 steps done\n")
	if r.out != "r_1: done, 1,256 of 1,256 steps done\n" {
		t.Errorf("the report is %q", r.out)
	}

	// Without an answer nothing happens, and that is no failure.
	stop := planned()
	stop.Brakes = []wire.Brake{{Kind: wire.BrakeManyReplaced, Side: "b", Files: 9100, Of: 12411}}
	c = newComparison(t, stop)
	c.fail = map[string]error{"start": &wire.Error{Code: wire.CodeNeedsAnswer, Message: "nobody has said yet what to do about it", Details: &wire.Details{Brakes: stop.Brakes}}}
	r = c.run(t, "", "runs", "start", "r_1")
	if r.code != exitSkipped {
		t.Errorf("without an answer: %+v", r)
	}
	contains(t, "without an answer", r.out+r.errOut, "STOP: 9,100 of 12,411 files", "--hold many_replaced\n", "--accept many_replaced\n", "nobody has said yet what to do about it (needs_answer)\n")

	c = newComparison(t, ended(wire.ResultDone, 1, 0))
	if r := c.run(t, "", "runs", "start", "r_1"); r.code != exitError || len(c.called()) != 0 || !strings.Contains(r.errOut, "this run has no plan that waits: done") {
		t.Errorf("a run that has ended: %+v", r)
	}
	for name, want := range map[string]string{"pause": "r_1: paused, 0 of 0 steps done\nmissing in backup (NAS): b.txt: the old one is in the trash, and the new one was not copied. Put it back with: " + c.home + " trash restore e_8\n", "cancel": "r_1: cancelled\n"} {
		c.groups, c.entries = planned().Groups, []wire.RunEntry{{ID: "e_2", Path: "b.txt", Group: "changed", Step: "copy", State: "open", To: "b", Trash: "e_8"}}
		r := c.run(t, "", "runs", name, "r_1")
		if calls := c.called(); r.code != exitOK || r.out != want || !slices.Equal(calls, []string{name + " r_1"}) {
			t.Errorf("%s: %q, %+v", name, calls, r)
		}
	}
}

// A password that is wrong does not become right by waiting. The command says what helps, and the run stays.
func TestRunThatNeedsSomebody(t *testing.T) {
	refused := looking()
	refused.Reason = &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "the server refused the sign-in"}
	c := newComparison(t, looking(), refused)
	r := c.run(t, "", "run", "Pictures")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "waiting: the server refused the sign-in\n", "The run r_1 goes on by itself as soon as it can. See how it goes with: "+c.home+" runs show r_1\n", "Give it up with: "+c.home+" runs cancel r_1\n",
		"the server refused the sign-in (remote_auth_failed)\n")
	if calls := c.called(); !slices.Equal(calls, []string{"compare j_1 false"}) {
		t.Errorf("the engine has got %q", calls)
	}

	// Neither does a server that wants a code from somebody. Without a terminal, nobody can give it here.
	wants := looking()
	wants.Reason = &wire.ErrorPayload{Code: wire.CodeCodeRequired, Message: "“NAS” wants something at the sign-in that only you have", Details: &wire.Details{SignIn: "c_nas"}}
	c = newComparison(t, looking(), wants)
	if r = c.run(t, "", "run", "Pictures", "--yes"); r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "a server that wants a code", r.errOut, "The run r_1 goes on by itself as soon as it can.", c.home+" connections sign-in c_nas\n", "(code_required)\n")
}

func TestTextsOfGroups(t *testing.T) {
	s := sides{"Documents", "NAS", wire.Job{}}
	for want, g := range map[string]wire.GroupCount{
		"1 new file: copy it to NAS, 2.05 kB":                                                                                           {Group: "new", To: "b", Files: 1, Bytes: 2048},
		"12 new files: copy them to NAS (but not 3 of them)":                                                                            {Group: "new", To: "b", Files: 12, Undone: 3},
		"12 new files: they are not copied":                                                                                             {Group: "new", To: "b", Files: 12, Undone: 12},
		"40 changed files: replace them in Documents":                                                                                   {Group: "changed", To: "a", Files: 40},
		"30 files have another name or place: rename them in NAS":                                                                       {Group: "moved", To: "b", Files: 30},
		"12 files were deleted in Documents: delete them in NAS":                                                                        {Group: "gone", To: "b", Files: 12},
		"12 files were deleted in Documents: they stay":                                                                                 {Group: "gone", Files: 12},
		"1,204 files that are only in NAS: delete them there":                                                                           {Group: "only_there", To: "b", Files: 1204},
		"1 file that is only in NAS: it stays":                                                                                          {Group: "only_there", Files: 1},
		"3 files are newer in NAS: replace them with the older ones":                                                                    {Group: "older", To: "b", Files: 3},
		"3 files are newer in NAS: they stay":                                                                                           {Group: "older", Files: 3},
		"2 files were changed in NAS: replace them with those of Documents, 1 B":                                                        {Group: "other_changed", To: "b", Files: 2, Bytes: 1},
		"1 file is missing in NAS, where it was deleted: it comes back":                                                                 {Group: "returns", To: "b", Files: 1},
		"4 files are different at the two sides, and no rule says which one is right":                                                   {Group: "conflict", Files: 4},
		"7 files have the same size at both sides, and nobody can tell whether they are the same":                                       {Group: "unclear", Files: 7},
		"1 name is a file at one side and a folder at the other: what NAS has goes to its trash, and that of Documents is copied there": {Group: "kind", To: "b", Files: 1},
		"New folders: make them in NAS":                                                                                                 {Group: "new", To: "b"},
		"Folders without files are only in NAS: delete them there":                                                                      {Group: "only_there", To: "b"},
		"3 files: brand_new": {Group: "brand_new", Files: 3},
		// Nobody has looked into a folder that stays anyway, so it is no file.
		"400 folders that are only in NAS: they stay":               {Group: "only_there", Files: 400, Folders: 400},
		"2 files and 1 folder were deleted in Documents: they stay": {Group: "gone", Files: 3, Folders: 1},
		// Somebody has said what happens with what nobody can tell.
		"7 files have the same size at both sides, and nobody can tell whether they are the same: replace them in NAS, 9 B": {Group: "unclear", To: "b", Files: 7, Bytes: 9},
	} {
		if got := groupText(g, s); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

// Before something is deleted, replaced or renamed, the question has the side and the number in it.
func TestQuestionBeforeTheWork(t *testing.T) {
	s := sides{"Documents", "NAS", wire.Job{}}
	for want, groups := range map[string][]wire.GroupCount{
		"Copy 52 files to NAS and delete 1,204 there":                      planned().Groups,
		"Copy 1 file to NAS":                                               {{Group: "returns", To: "b", Files: 1}, {Group: "only_there", Files: 9}},
		"Copy 9 files to NAS, rename 2 there and delete 1 there":           {{Group: "older", To: "b", Files: 9}, {Group: "moved", To: "b", Files: 2}, {Group: "gone", To: "b", Files: 1}},
		"Delete 3 files in NAS":                                            {{Group: "gone", To: "b", Files: 5, Undone: 2}},
		"Rename 1 file in NAS":                                             {{Group: "moved", To: "b", Files: 1}},
		"Copy 1 file to NAS, copy 2 files to Documents and delete 3 there": {{Group: "new", To: "b", Files: 1}, {Group: "new", To: "a", Files: 2}, {Group: "gone", To: "a", Files: 3}},
		"Copy 7 files to NAS":                                              {{Group: "unclear", To: "b", Files: 7}, {Group: "unclear", Files: 2}},
		"Replace 1 thing in NAS by a file or folder of the same name":      {{Group: "kind", To: "b", Files: 1}},
		"Copy 3 files to NAS, replace 2 things there by a file or folder of the same name and delete 1 there": {{Group: "new", To: "b", Files: 3}, {Group: "kind", To: "b", Files: 2}, {Group: "gone", To: "b", Files: 1}},
		"Do 4 steps in NAS": nil,
	} {
		if got := tallyOf(wire.Run{Groups: groups, Steps: wire.StepCounts{Total: 4}}).text(s); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// Whoever reads the plan of a run must not take what was not read for what is not there, or what was not done for what was.
func TestReportsOfWhatWasNotDone(t *testing.T) {
	for name, r := range map[string]wire.Run{
		"at work":   looking(),
		"paused":    func() wire.Run { r := looking(); r.State = wire.RunPaused; return r }(),
		"cancelled": func() wire.Run { r := looking(); r.State, r.Result = wire.RunEnded, wire.ResultCancelled; return r }(),
		"stopped":   func() wire.Run { r := looking(); r.State, r.Result = wire.RunEnded, wire.ResultStopped; return r }(),
	} {
		got := newComparison(t, r).run(t, "", "runs", "show", "r_1")
		contains(t, name, got.out, "The two folders were not compared to the end, so nobody knows yet what is different.\n", "!There is no difference", "!: 12,000 files")
	}

	// The list of a folder can lack something that no row names.
	lacks := ended(wire.ResultNeedsYou, 0, 0)
	lacks.Look = wire.LookProgress{Folders: 1, FoldersKnown: 1, FilesA: 2, FilesB: 2, Equal: 2}
	lacks.Groups, lacks.Notes = nil, []string{"“photos”: some names cannot be shown"}
	contains(t, "a list that lacks something", newComparison(t, lacks).run(t, "", "runs", "show", "r_1").out, "There is no difference in what could be read, but not everything could.\n“photos”: some names cannot be shown\n", "!There is no difference.")

	copied := planned()
	copied.Look.FilesB, copied.Look.NewestB = 0, nil
	copied.Groups = []wire.GroupCount{{Group: "new", To: "b", Files: 12}, {Group: "gone", Files: 1, Folders: 1}, {Group: "only_there", Files: 3, Folders: 2}}
	got := newComparison(t, copied).run(t, "", "runs", "show", "r_1")
	contains(t, "with folders that nobody has read", got.out, "no files, not counting what is in 3 folders that only it has.\n", "1 file and 2 folders that are only in backup (NAS): they stay\n")

	for want, e := range map[string]wire.RunEntry{
		"not done": {Group: "gone", Step: "delete", State: "left"},
		"not done, and the old one is in the trash": {Group: "changed", Step: "copy", State: "left", Trash: "e_1"},
		"nothing, as you have said":                 {Group: "gone", Step: "none", Choice: "leave", State: "left"},
		"delete":                                    {Group: "gone", Step: "delete", State: "open"},
	} {
		if got := whatHappens(e); got != want {
			t.Errorf("%+v: got %q, want %q", e, got, want)
		}
	}
}

func TestLineOfALook(t *testing.T) {
	now := time.Now()
	l := looking().Look
	l.Now, l.NowNames, l.NowSince = "photos/raw", 120000, ptr(now.Add(-40*time.Second))
	if got, want := describeLook(l, now), "Comparing: 12,400 folders read, at least 3,100 to go. 412,000 files so far. Reading “photos/raw” for 40 seconds, 120,000 names so far."; got != want {
		t.Errorf("got %q", got)
	}
	l = wire.LookProgress{Folders: 1, FoldersKnown: 1, FilesA: 1, Now: "x", NowSince: &now}
	if got, want := describeLook(l, now), "Comparing: 1 folder read. 1 file so far."; got != want {
		t.Errorf("got %q", got)
	}
}

func TestDayOf(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 30, 0, 0, time.Local)
	for want, at := range map[string]time.Time{"today 00:10": now.Add(-20 * time.Minute), "yesterday 23:50": now.Add(-40 * time.Minute), "30 December 2025": now.AddDate(0, 0, -2), "3 March": time.Date(2026, 3, 3, 1, 0, 0, 0, time.Local)} {
		if got := dayOf(at, now); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// A file, a server, a job and what a server says can have any name. None of it may move the cursor, change the title of the window or look like a line of ours.
func TestNamesCannotChangeTheTerminal(t *testing.T) {
	const evil = "x\x1b]0;title\x07\u202e\u009b2J\r\nThe run is done.\n"
	c := newComparison(t, planned())
	c.listed[1].Label = evil
	c.all[0].Name, c.all[0].B.Path, c.all[0].A.Path, c.all[0].LeaveOut = evil, "b/"+evil, c.all[0].A.Path+"/"+evil, []string{evil}
	c.all[0].Needs, c.all[0].LastRun = "waits", ptr(looking())
	c.all[0].LastRun.Reason, c.all[0].LastRun.WaitsSince = &wire.ErrorPayload{Code: wire.CodeRemoteError, Message: evil}, ptr(time.Now())
	c.all[0].LastRun.Look.LeftOut = []wire.LeftOut{{Pattern: evil, Names: 1}}
	c.entries = entriesOfAPlan()
	for i := range c.entries {
		c.entries[i].Path += evil
		if c.entries[i].Error != nil {
			c.entries[i].Error.Message = evil
		}
	}
	c.entries = append(c.entries, wire.RunEntry{ID: "e_9", Path: evil, Group: "gone", To: "b", State: "failed", Step: "delete", Trash: "e_1", Error: &wire.ErrorPayload{Message: evil}})
	c.queue.trash = map[string]wire.Trash{"": {Entries: []wire.TrashEntry{binned("e_9", evil, wire.File, nil)}}}
	c.check.Warnings = []string{evil}
	refused := &wire.Error{Code: wire.CodeInUse, Message: evil, Details: &wire.Details{Run: "r_1", Jobs: []string{"j_1"}}}
	plan := planned()
	plan.Notes = []string{evil}
	plan.Groups = append(plan.Groups, wire.GroupCount{Group: "left", Files: 1}, wire.GroupCount{Group: "unclear", Files: 1}, wire.GroupCount{Group: evil, Files: 1})
	for _, kind := range []string{wire.BrakeOtherSide, wire.BrakeEmpty, wire.BrakeNoRoom, wire.BrakeManyDeleted, wire.BrakeManyReplaced, wire.BrakeWentBack, wire.BrakeEmptiedFolder, evil} {
		plan.Brakes = append(plan.Brakes, wire.Brake{Kind: kind, Side: "b", Folder: evil, Files: 3, Of: 4})
	}
	failed, busy := ended(wire.ResultStopped, 1, 1), looking()
	failed.Reason, busy.Look.Now, busy.Look.NowSince = &wire.ErrorPayload{Message: evil}, evil, ptr(time.Now().Add(-time.Hour))
	for _, args := range [][]string{
		{"compare", "/srv/" + "x", "c_nas:x"}, {"run", "j_1"}, {"run", "--yes", "j_1"}, {"jobs"}, {"jobs", "show", "j_1"}, {"jobs", "change", "j_1", "--copy"}, {"jobs", "rm", "j_1"}, {"jobs", "change", "j_1", "--take-in", "x"},
		{"jobs", "add", evil, "/srv/x", "c_nas:x"}, {"runs", "j_1"}, {"runs", evil}, {"runs", "show", "r_1"}, {"runs", "choose", "r_1", evil, "--do"}, {"runs", "choose", "r_1", "none" + evil, "--do"}, {"runs", "choose", "r_1", "x", "--use", evil},
		{"runs", "start", "r_1"}, {"connections", "rm", "c_nas"}, {"trash", "--run", "r_1"},
	} {
		c.noDelete = refused
		c.fail = map[string]error{"remove": refused, "start": &wire.Error{Code: wire.CodeNeedsAnswer, Message: evil, Details: &wire.Details{Brakes: plan.Brakes}}}
		c.steps, c.after = []wire.Run{busy, plan}, nil
		if slices.Contains(args, "--yes") {
			c.steps = []wire.Run{busy, failed}
		} else if args[0] == "runs" {
			c.steps = []wire.Run{plan}
		}
		all := c.all
		r := c.run(t, "", args...)
		c.all = all // add has changed them
		for _, text := range []string{r.out, r.errOut} {
			for line := range strings.Lines(text) {
				if line = strings.TrimSuffix(line, "\n"); strings.ContainsFunc(line, dangerous) || strings.HasPrefix(line, "The run is done.") {
					t.Errorf("%q: a line is %q", args, line)
				}
			}
		}
		if !strings.Contains(r.out+r.errOut, `\x1b]0;title`) && args[0] != "trash" && args[1] != "change" && (args[0] != "runs" || len(args) > 2) {
			t.Errorf("%q: the names are missing in %+v", args, r)
		}
	}
}
