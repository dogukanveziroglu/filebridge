package main

import (
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Nothing that programs have saved goes before somebody has seen what it is and has said so.
func TestGiveUpAtTheTerminal(t *testing.T) {
	f := startFake(t)
	f.changes.all = []wire.Change{unsentFile("w_1", wire.ChangeFailed, nil)}
	question := "This deletes what programs have saved in c_1:docs/w_1, and no server has it: 2.05 kB, since " + savedAt.Local().Format(timeFormat) +
		".\nNobody can bring that back. To go on, type \"delete\": "
	if r := f.atTerminal(t, []string{"unsent", "give-up", "w_1"}, talk{question, "yes\n"}); r.code != exitError || f.changes.took() != "" {
		t.Errorf("after another word: %+v", r)
	}
	if r := f.atTerminal(t, []string{"unsent", "give-up", "w_1"}, talk{question, "delete\n"}); r.code != exitOK || r.out != "Deleted.\n" || f.changes.took() != "w_1 give up 7" {
		t.Errorf("after the word: %+v", r)
	}
	f.changes.refuses = wire.Errorf(wire.CodeChanged, `"docs/w_1" was saved again since you have looked`)
	r := f.atTerminal(t, []string{"unsent", "give-up", "w_1"}, talk{question, "delete\n"})
	if r.code != exitError {
		t.Errorf("saved again meanwhile: %+v", r)
	}
	contains(t, "errors", r.errOut, "was saved again")
}
