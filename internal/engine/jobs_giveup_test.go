//go:build unix

package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/jobs"
	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A server does not answer any more while a run deletes something there, and somebody cancels the run. It waits, also with the next engine, and as long as it
// does, neither its job nor the connection can go. Only when somebody has said that the server never comes back, both can. If it comes back after all, the
// next comparison shows what is there, and nothing that is in the list of the trash stands in its way.
func TestRunWhoseServerNeverComesBack(t *testing.T) {
	for _, comesBack := range []bool{false, true} {
		t.Run(map[bool]string{false: "for good", true: "it comes back"}[comesBack], func(t *testing.T) {
			asked, does := make(chan bool, 1), make(chan bool)
			n := newShownServer(t, testssh.Config{OnCommand: func(method, path, target string, do func() error) error {
				if path == "/target/gone" && strings.Contains(target, names.Trash) {
					asked <- true
					if !<-does {
						return errors.New("the server is gone")
					}
				}
				return do()
			}})
			if _, err := n.Volumes().Unmount(t.Context(), n.volume.ID, false); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(n.volumes.Remove(t.Context(), n.volume.ID), os.MkdirAll(filepath.Join(n.home, "original"), 0o700), os.WriteFile(filepath.Join(n.home, "original", "kept"), []byte("kept"), 0o600)); err != nil {
				t.Fatal(err)
			}
			n.server.Mkdir("/target")
			n.server.WriteFile("/target/gone", "only here")
			job, err := n.Jobs().Add(t.Context(), wire.NewJob{Name: "Backup", A: n.here("original"), B: wire.Location{Connection: "c_nas", Path: "target"}, Mode: wire.ModeMirror})
			if err != nil {
				t.Fatal(err)
			}
			compares := func() wire.Run {
				t.Helper()
				r, err := n.Jobs().Compare(t.Context(), job.ID, false)
				if err != nil {
					t.Fatal(err)
				}
				return ready(t, n.Jobs(), r.ID)
			}
			waits := func(what string, is func(r wire.Run) bool, run string) wire.Run {
				t.Helper()
				for end := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
					r, err := n.Jobs().Run(t.Context(), run)
					if err != nil || time.Now().After(end) {
						t.Fatalf("%s: %+v, %v", what, r, err)
					}
					if is(r) {
						return r
					}
				}
			}

			run := compares()
			if _, err := n.Jobs().Start(t.Context(), run.ID, wire.StartRun{Seen: run.Seen}); err != nil {
				t.Fatal(err)
			}
			<-asked
			cancelled := make(chan struct{})
			go func() {
				defer close(cancelled)
				_, _ = n.Jobs().Cancel(context.WithoutCancel(t.Context()), run.ID) // it waits for some seconds
			}()
			asks := func(r wire.Run) bool { return r.Unanswered != nil }
			if r := waits("it is cancelled", asks, run.ID); r.State != wire.RunWorking || r.Unanswered.Deletions != 1 || r.Unanswered.Renames != 0 || !slices.Equal(r.Unanswered.Servers, []string{"Cellar"}) {
				t.Errorf("the question is about %+v, %+v", r, r.Unanswered)
			}
			<-cancelled
			if !comesBack {
				n.server.StallConnections() // or it would still answer with that error
				close(does)
				n.server.Close()
				if err := n.realCore.Close(); err != nil {
					t.Errorf("the end beside a run that waits: %v", err)
				}
				if err := n.start(); err != nil {
					t.Fatal(err)
				}
				waits("the next engine has begun", asks, run.ID)
			}
			for what, err := range map[string]error{"the job": n.Jobs().Remove(t.Context(), job.ID), "the connection": n.realCore.Delete("c_nas", true)} {
				if wire.CodeOf(err) != wire.CodeInUse {
					t.Errorf("%s goes, although the run still waits: %v", what, err)
				}
			}

			r, err := n.Jobs().GiveUp(t.Context(), run.ID)
			if err != nil || r.State != wire.RunEnded || r.Unanswered != nil || r.Result != wire.ResultCancelled || r.Steps.Failed != 1 {
				t.Fatalf("at the end: %+v, %v", r, err)
			}
			page, err := n.Jobs().Entries(t.Context(), run.ID, jobs.Filter{State: "failed"})
			if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != "gone" || page.Entries[0].Error == nil || page.Entries[0].Error.Code != wire.CodeRemoteError || page.Entries[0].Trash != "" {
				t.Errorf("what has failed is %+v, %v", page.Entries, err)
			}
			if comesBack {
				does <- true // long after anybody has waited for it
				waits("the server has done it", func(wire.Run) bool { _, isThere := n.server.ReadFile("/target/gone"); return !isThere }, run.ID)
				if again := compares(); again.State != wire.RunEnded || again.Result != wire.ResultDone || len(again.Groups) != 0 {
					t.Errorf("the next comparison finds %+v, and the server has %v", again, n.server.Tree("/target"))
				}
				trash, err := n.queue.Trash(t.Context(), wire.TrashFilter{Run: &run.ID}, "")
				if err != nil || len(trash.Entries) != 1 || trash.Entries[0].Path != "target/gone" {
					t.Errorf("the trash has %+v, %v", trash.Entries, err)
				}
			}
			if err := n.Jobs().Remove(t.Context(), job.ID); err != nil {
				t.Errorf("the job: %v", err)
			}
			if err := n.realCore.Delete("c_nas", true); err != nil {
				t.Errorf("the connection: %v", err)
			}
		})
	}
}
