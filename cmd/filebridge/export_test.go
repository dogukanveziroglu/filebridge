package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestExport(t *testing.T) {
	f := startFake(t)
	f.listed = []wire.Connection{{ID: wire.LocalID, Label: "This computer", BuiltIn: true}, {ID: "c_a", Label: "NAS"}, {ID: "c_b", Label: "Gate"}, {ID: "c_c", Label: "Twice"}, {ID: "c_d", Label: "Twice"}}
	f.exported = wire.Export{File: "{the file}\n", Names: []string{"NAS", "Gate"}, Added: []string{"Gate"}, StillNamed: []string{"NAS"},
		LeftOut: []wire.ExportNote{{Connection: "NAS", Message: "the note"}, {Connection: "Gate", Message: "the note"}, {Connection: "NAS", Field: "token", Message: "the sign-in"}}}
	folder := t.TempDir()
	file := filepath.Join(folder, "nas.json")
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	r := f.run(t, "", "export", "NAS", "-f", file)
	if info, err := os.Stat(file); err != nil || r.code != exitOK || read() != "{the file}\n" || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("got %+v, %v", r, err)
	}
	contains(t, "export", r.out, "2 connections are in "+file+". Take them over there with: filebridge import nas.json\n", "Also in it, because the others lead nowhere without them: Gate\n", "No password is in it.\n",
		"  NAS, Gate: the note\n", "  NAS: the sign-in\n", "still in a folder or an address of: NAS\n")
	if want := (wire.NewExport{Connections: []string{"c_a"}, Users: true}); len(f.exports) != 1 || !reflect.DeepEqual(f.exports[0], want) {
		t.Errorf("asked for %+v", f.exports)
	}

	// Nothing is replaced without a word, and no half file stays.
	f.exported.File = "{another}\n"
	r = f.run(t, "", "export", "--all", "--no-users", "--notes", "-f", file)
	if r.code != exitError || read() != "{the file}\n" || !strings.Contains(r.errOut, "add: --replace") {
		t.Errorf("a file that is there: %+v", r)
	}
	if want := (wire.NewExport{Connections: []string{"c_a", "c_b", "c_c", "c_d"}, Notes: true}); !reflect.DeepEqual(f.exports[1], want) {
		t.Errorf("asked for %+v", f.exports[1])
	}
	if r = f.run(t, "", "export", "--all", "-f", file, "--replace"); r.code != exitOK || read() != "{another}\n" {
		t.Errorf("--replace: %+v", r)
	}
	if left, err := os.ReadDir(folder); err != nil || len(left) != 1 {
		t.Errorf("there are %v, %v", left, err)
	}
	if r = f.run(t, "", "export", "NAS", "-f", "-"); r.code != exitOK || r.out != "{another}\n" || !strings.Contains(r.errOut, "No password is in it.") {
		t.Errorf("standard output: %+v", r)
	}
	if r = f.run(t, "", "export", "NAS", "--notes", "-f", "-"); r.code != exitOK || !strings.Contains(r.errOut, "except for what people have written into the notes") {
		t.Errorf("with the notes: %+v", r)
	}
	r = f.run(t, "", "export", "NAS", "-f", file, "--replace", "--json")
	var answer wire.Export
	if err := json.Unmarshal([]byte(r.out), &answer); err != nil || r.code != exitOK || answer.File != "{another}\n" {
		t.Errorf("--json: %+v, %v", r, err)
	}
	asked := len(f.exports)
	for _, args := range []string{"", "NAS", "-f x", "NAS --all -f x", "NAS -f - --json", "Twice -f x"} {
		if r := f.run(t, "", append([]string{"export"}, strings.Fields(args)...)...); r.code != exitUsage || len(f.exports) != asked {
			t.Errorf("%q: %+v", args, r)
		}
	}
	f.listed = f.listed[:1]
	if r := f.run(t, "", "export", "--all", "-f", filepath.Join(folder, "x")); r.code != exitError || !strings.Contains(r.errOut, "there are no connections yet") {
		t.Errorf("without any: %+v", r)
	}
}
