package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestJobsAdd(t *testing.T) {
	c := newComparison(t, planned())
	c.check.Warnings = []string{"Rights, owners and links are not copied."}
	r := c.run(t, "", "jobs", "add", "My \x1b[31mPictures", "/srv/Documents", "NAS:backup", "--delete-extra", "--may-delete", "7", "--with-system-files", "--leave-out", "*.tmp")
	want := "The job “My \\x1b[31mPictures” is there. backup (NAS) becomes like Documents. What is only in backup (NAS) goes to the trash there.\nCompare the two folders now with: " + c.home + " run " + quote(`My \x1b[31mPictures`) + "\n"
	if r.code != exitOK || r.out != want || r.errOut != "Warning: Rights, owners and links are not copied.\n" {
		t.Errorf("got %+v\nwant %s", r, want)
	}
	calls := c.called()
	if len(calls) != 2 || calls[0] != "check" || !strings.Contains(calls[1], `"mode":"mirror","leave_out":["*.tmp"],"with_system_files":true,"keep_both":false,"may_delete":7,"schedule":null,"keep":null}`) {
		t.Errorf("the engine has got %q", calls)
	}

	// The engine says what is not possible yet, and gets all of it.
	r = c.run(t, "", "jobs", "add", "X", "/srv/Documents", "NAS:backup", "--both", "--at", "03:00", "--on", "mon,fri", "--on-change", "--keep-days", "9", "--keep-both")
	calls = c.called()
	if len(calls) != 2 || !strings.Contains(calls[1], `"mode":"both","leave_out":[],"with_system_files":false,"keep_both":true,"may_delete":null,"schedule":{"at":["03:00"],"days":["mon","fri"],"changes":true},"keep":{"days":9,"versions":3}}`) {
		t.Errorf("the engine has got %q, %+v", calls, r)
	}

	// A server that is away is no reason to have no job, but everything else that the check finds is.
	for code, isMade := range map[wire.Code]bool{wire.CodeRemoteUnreachable: true, wire.CodeBadRequest: false, wire.CodeNotFound: false} {
		c.fail = map[string]error{"check": &wire.Error{Code: code, Message: "the check says no"}}
		r := c.run(t, "", "jobs", "add", "X", "/srv/Documents", "NAS:backup")
		if calls := c.called(); (r.code == exitOK) != isMade || (len(calls) == 2) != isMade || !strings.Contains(r.errOut, "the check says no") {
			t.Errorf("%s: %q, %+v", code, calls, r)
		}
	}
}

func TestJobsChange(t *testing.T) {
	c := newComparison(t, planned())
	c.all[0].LeaveOut = []string{"*.tmp", "cache/"}
	c.all[0].Schedule = &wire.Schedule{At: []string{"03:00"}, Days: []string{"mon"}, Changes: true}
	c.all[0].Keep = &wire.Keep{Days: 30, Versions: 3}
	for args, want := range map[string]string{
		"--name New":                                `{"name":"New"}`,
		"--copy":                                    `{"mode":"copy"}`,
		"--delete-extra --may-delete 9":             `{"mode":"mirror","may_delete":9}`,
		"--may-delete 0":                            `{"may_delete":null}`,
		"--take-in cache/ --leave-out /x":           `{"leave_out":["*.tmp","/x"]}`,
		"--take-in cache/ --take-in *.tmp":          `{"leave_out":[]}`,
		"--leave-out *.tmp":                         `{"leave_out":["*.tmp","cache/"]}`,
		"--with-system-files=false --keep-both":     `{"with_system_files":false,"keep_both":true}`,
		"--by-hand --keep-all":                      `{"schedule":null,"keep":null}`,
		"--every 60":                                `{"schedule":{"every":60,"changes":true}}`,
		"--at 04:00 --at 16:00":                     `{"schedule":{"at":["04:00","16:00"],"days":["mon"],"changes":true}}`,
		"--on tue,wed --on-change=false":            `{"schedule":{"at":["03:00"],"days":["tue","wed"]}}`,
		"--keep-versions 0":                         `{"keep":{"days":30,"versions":0}}`,
		"--keep-days 7 --name Pictures --leave-out": "",
	} {
		r := c.run(t, "", append([]string{"jobs", "change", "PICTURES"}, strings.Fields(args)...)...)
		calls := c.called()
		if want == "" {
			if r.code != exitUsage || len(calls) != 0 {
				t.Errorf("%s: %q, %+v", args, calls, r)
			}
			continue
		}
		if r.code != exitOK || !slices.Equal(calls, []string{"change j_1 " + want}) {
			t.Errorf("%s: the engine has got %q, want %s; %+v", args, calls, want, r)
		}
	}
}

// A mistake must not change more than what was meant, and an empty variable of a script is one.
func TestWrongCommandsAboutJobs(t *testing.T) {
	c := newComparison(t, planned())
	for _, args := range [][]string{
		{"compare", "/srv/Documents"},
		{"compare", "/srv/Documents", ""},
		{"compare", "--only-look", "--yes", "/srv/Documents", "NAS:backup"},
		{"compare", "--delete-extra", "--both", "/srv/Documents", "NAS:backup"},
		{"run"}, {"run", ""}, {"run", "--yes", "--only-look", "Pictures"},
		{"jobs", "add", "", "/srv/Documents", "NAS:backup"}, {"jobs", "add", "X", "/srv/Documents"},
		{"jobs", "change", "Pictures"}, {"jobs", "change", "Pictures", "--copy=false"}, {"jobs", "change", "Pictures", "--take-in", "none"},
		{"jobs", "change", "Pictures", "--by-hand", "--every", "60"}, {"jobs", "change", "Pictures", "--keep-all", "--keep-days", "60"}, {"jobs", "change", "Pictures", "--copy", "--delete-extra"},
		{"jobs", "rm", ""}, {"jobs", "rm"}, {"runs"}, {"runs", "Pictures", "x"},
		{"runs", "show", "r_1", "--group", ""}, {"runs", "choose", "r_1"}, {"runs", "choose", "r_1", "--do"}, {"runs", "choose", "r_1", "a.txt"},
		{"runs", "choose", "r_1", "a.txt", "--group", "new", "--do"}, {"runs", "choose", "r_1", "--group", "", "--do"}, {"runs", "choose", "r_1", "a.txt", "", "--do"},
		{"runs", "choose", "r_1", "a.txt", "--do", "--leave"}, {"runs", "choose", "r_1", "a.txt", "--do", "--use", "first"}, {"runs", "choose", "r_1", "a.txt", "--use", "third"},
		{"runs", "start"}, {"trash", "--run", ""},
	} {
		r := c.run(t, "", args...)
		if calls := c.called(); r.code != exitUsage || len(calls) != 0 {
			t.Errorf("%q: %q, %+v", args, calls, r)
		}
	}
	if r := c.run(t, "", "run", "Nothing"); r.code != exitError || !strings.Contains(r.errOut, `there is no job with the name "Nothing". See: `+c.home+" jobs\n") {
		t.Errorf("an unknown name: %+v", r)
	}
}

func TestListOfJobs(t *testing.T) {
	c := newComparison(t, planned())
	now := time.Now()
	none := pictures()
	none.ID, none.Name = "j_2", ""
	old := pictures()
	old.ID, old.Name, old.Needs, old.LastRun = "j_3", "A\nB\u202e", "waits", ptr(looking())
	old.LastRun.Reason, old.LastRun.WaitsSince = &wire.ErrorPayload{Code: wire.CodeRemoteAuthFailed, Message: "the password of NAS was refused\x07"}, &now
	few := pictures()
	few.ID, few.Name, few.Needs, few.NeedsYou, few.LastRun = "j_4", "Few", "entries", 4, ptr(ended(wire.ResultNeedsYou, 3, 1))
	c.all = []wire.Job{old, few, none}
	r := c.run(t, "", "jobs")
	contains(t, "the list", r.out, "NAME", "ORIGINAL", `A\x0aB\u202e  `+onScreen("/srv/Documents")+"  NAS:backup  by hand   looking", "waits since today ", ": the password of NAS was refused\\x07\n",
		"Few ", "needs you, 2026-12-31 10:01:00  4 files or folders need you\n", "j_2 ", "never", "!\x07", "!\u202e")
	if lines := strings.Count(r.out, "\n"); r.code != exitOK || lines != 4 {
		t.Errorf("%d lines in %+v", lines, r)
	}
	var all []wire.Job
	if r := c.run(t, "", "jobs", "list", "--json"); json.Unmarshal([]byte(r.out), &all) != nil || len(all) != 3 {
		t.Errorf("--json: %+v", r)
	}
	c.all = nil
	if r := c.run(t, "", "jobs"); r.out != "There are no jobs. To compare two folders, see: "+c.home+" compare --help\n" {
		t.Errorf("without any: %+v", r)
	}

	for needs, want := range map[string]string{
		"": "", "stopped": "stopped: Documents is not there", "not_seen": "does not run by itself until you have looked at it once", "late": "the last complete run was 12 days ago", "a new one": "a new one",
	} {
		j := few
		j.Needs, j.LastRun, j.LastComplete = needs, ptr(ended(wire.ResultStopped, 0, 0)), ptr(now.Add(-12*24*time.Hour-time.Minute))
		j.LastRun.Reason = &wire.ErrorPayload{Message: "Documents is not there"}
		if got := whatItNeeds(j, now); got != want {
			t.Errorf("%q: got %q, want %q", needs, got, want)
		}
	}
}

func TestOneJob(t *testing.T) {
	c := newComparison(t, planned())
	last := ended(wire.ResultDone, 3, 0)
	last.Look.LeftOut = []wire.LeftOut{{Pattern: "*.tmp", Names: 1204}}
	c.all[0].LastRun, c.all[0].MayDelete = &last, ptr(int64(7))
	r := c.run(t, "", "jobs", "show", "Pictures")
	want := `Name:       Pictures
ID:         j_1
Original:   ` + onScreen("/srv/Documents") + `
Target:     NAS:backup
Does:       backup (NAS) becomes like Documents. What is only in backup (NAS) goes to the trash there.
Leaves out: *.tmp (1,204 names in the last run)
Stops:      if more than 7 files would be deleted
Last run:   done, 2026-12-31 10:01:00
            See: ` + c.home + ` runs show r_1
`
	if r.code != exitOK || r.out != want {
		t.Errorf("got %d\n%s\nwant\n%s", r.code, r.out, want)
	}
	for args, call := range map[string]string{"rm": "remove j_1", "pause": "paused j_1 true", "resume": "paused j_1 false"} {
		r := c.run(t, "", "jobs", args, "j_1")
		if calls := c.called(); r.code != exitOK || r.out == "" || !slices.Equal(calls, []string{call}) {
			t.Errorf("%s: %q, %+v", args, calls, r)
		}
	}
	// A run that is at work is in the way, and the command says which one and how to end it.
	c.fail = map[string]error{"remove": &wire.Error{Code: wire.CodeInUse, Message: "“Pictures” is at work.", Details: &wire.Details{Run: "r_7"}}}
	r = c.run(t, "", "jobs", "rm", "Pictures")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "in use", r.errOut, "The run: "+c.home+" runs show r_7\n", "End it with: "+c.home+" runs cancel r_7\n", "!resume")
}

// Who removes a connection of a job hears what has to go first.
func TestRemoveTheConnectionOfAJob(t *testing.T) {
	c := newComparison(t, planned())
	c.all[0].Name = "-odd name"
	c.noDelete = &wire.Error{Code: wire.CodeInUse, Message: "this connection has a side of the job", Details: &wire.Details{Jobs: []string{"j_1", "j_gone"}, Run: "r_1"}}
	r := c.run(t, "", "connections", "rm", "c_nas")
	if r.code != exitError {
		t.Errorf("got %+v", r)
	}
	contains(t, "errors", r.errOut, "  "+c.home+" jobs rm -- "+quote("-odd name")+"\n", "  "+c.home+" jobs rm j_gone\n", "runs cancel r_1\n")
}

// What a command prints as a place is what the next one takes: the name of the connection, or its ID where the name could mean something else.
func TestPlacesWithNames(t *testing.T) {
	c := newComparison(t, planned())
	j := pictures()
	for label, want := range map[string]string{
		"NAS": "NAS:backup", "My server": "My server:backup", "a/b": "c_nas:backup", "C": "c_nas:backup", "x:y": "c_nas:backup", "local": "c_nas:backup", "c_other": "c_nas:backup", "Twice": "c_nas:backup", "": "c_nas:backup",
		"N\u202eSA": "c_nas:backup", // a terminal shows it in another way, and what it shows is no name
	} {
		c.listed = []wire.Connection{{ID: "local", Label: "This computer", BuiltIn: true}, {ID: "c_nas", Label: label}, {ID: "c_2", Label: "Twice"}}
		c.all = []wire.Job{j}
		if r := c.run(t, "", "jobs"); !strings.Contains(r.out, "  "+want+"  by hand") {
			t.Errorf("%q: want %q in %s", label, want, r.out)
		}
	}
	c.all[0].NameA, c.all[0].NameB = "Documents", "backup (NAS)"
	if r := c.run(t, "", "jobs", "--json"); !strings.Contains(r.out, `"b":{"connection":"c_nas","path":"backup"}`) || !strings.Contains(r.out, `"b_name":"backup (NAS)"`) {
		t.Errorf("as JSON: %s", r.out)
	}
}
