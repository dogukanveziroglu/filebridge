package licences

import (
	"bytes"
	"compress/gzip"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dogukanveziroglu/filebridge/internal/licences/linked"
)

// TestEveryLinkedModuleIsReviewed compares the licence of every module that is linked into the program with the list in reviewed.txt.
func TestEveryLinkedModuleIsReviewed(t *testing.T) {
	// Reading go.mod here makes the test cache notice a changed dependency. It does
	// not see what the go command reads.
	if _, err := os.ReadFile("../../go.mod"); err != nil {
		t.Fatal(err)
	}
	modules, err := linked.Modules(linked.Targets, true)
	if err != nil {
		t.Fatal(err)
	}
	list, err := linked.Parse([]byte(reviewed))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range linked.Compare(modules, list, true) {
		t.Error(problem)
	}

	// What the releases say about them. It has every module, and each licence that wants the source to be named has it.
	text, err := linked.Text("windows/amd64", modules, list, []linked.Package{{Name: "react", Version: "1.2.3", Licence: "MIT", Text: "the terms of react"}})
	if err != nil {
		t.Fatal(err)
	}
	for path := range modules {
		if !strings.Contains(text, "\n  "+path+" ") {
			t.Errorf("%s is not in the text", path)
		}
	}
	for _, want := range []string{"react (in the screens) 1.2.3: MIT", "\nthe terms of react\n", "WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos, https://github.com/winfsp/winfsp",
		"LGPL-3.0: https://proxy.golang.org/github.com/cloudsoda/sddl/@v/", "MPL-2.0: https://proxy.golang.org/github.com/hashicorp/go-uuid/@v/",
		"MPL-2.0: https://proxy.golang.org/golang.org/x/net/@v/", "\nMozilla Public License, version 2.0\n",
		"GNU LESSER GENERAL PUBLIC LICENSE", "\n                    GNU GENERAL PUBLIC LICENSE\n", "Copyright (c) 2009 The Go Authors", "\nCopyright Amazon.com, Inc. or its affiliates. All Rights Reserved."} {
		if !strings.Contains(text, want) {
			t.Errorf("the text does not have %q", want)
		}
	}
	if n := strings.Count(text, "\n                                 Apache License\n                           Version 2.0, January 2004\n"); n > 25 {
		t.Errorf("the Apache License is there %d times", n)
	}
}

func TestTextOfTheProgram(t *testing.T) {
	text, isWhole, err := read(fstest.MapFS{})
	if err != nil || isWhole || !strings.Contains(text, "not built as a release") || !strings.Contains(text, "\n  github.com/rclone/rclone: MIT\n") {
		t.Errorf("without the texts: %v %v\n%.300s", isWhole, err, text)
	}
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	w.Write([]byte("all terms"))
	w.Close()
	if text, isWhole, err := read(fstest.MapFS{"built/" + Built: {Data: packed.Bytes()}}); text != "all terms" || !isWhole || err != nil {
		t.Errorf("with the texts: %q %v %v", text, isWhole, err)
	}
}
