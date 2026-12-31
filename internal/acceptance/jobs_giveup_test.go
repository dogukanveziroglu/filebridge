//go:build unix

package acceptance

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A server is switched off for good while a run deletes something there. The run was cancelled and waits, also in the next engine, and nothing gives it up by
// itself. The commands say what can still happen, a script has to say that it means it, and after that the job and the connection can go.
func TestJobsWithAServerThatIsGone(t *testing.T) {
	t.Parallel()
	e := start(t)
	asked, isGone := make(chan struct{}, 1), make(chan struct{})
	server := testssh.Start(t, testssh.Config{OnCommand: func(_, path, target string, do func() error) error {
		if path != "/backup/old.txt" || !strings.Contains(target, names.Trash) {
			return do()
		}
		asked <- struct{}{}
		<-isGone
		return errors.New("there is no server any more")
	}})
	server.Mkdir("/backup")
	server.WriteFile("/backup/old.txt", "only here")
	nas := e.labelled("NAS", "sftp", server.Options())
	_, err := e.list(nas, "")
	if err := e.trust(wantChallenge(t, err), wire.DecisionAccept); err != nil {
		t.Fatal(err)
	}
	source := e.here()
	put(t, source.root, map[string]string{"docs/new.txt": "a letter"})
	run := func(code int, args []string, texts ...string) {
		t.Helper()
		out, errOut, got := e.run("", args...)
		if got != code {
			t.Errorf("%q ended with code %d, want %d", args, got, code)
		}
		wantTexts(t, fmt.Sprintf("%q", args), out+errOut, texts...)
	}
	run(0, []string{"jobs", "add", "Backup", source.root + "/docs", nas + ":backup", "--delete-extra"}, "The job “Backup” is there.")
	var all []wire.Job
	if err := e.do(http.MethodGet, "/v1/jobs", nil, &all); err != nil || len(all) != 1 {
		t.Fatalf("the jobs are %+v, %v", all, err)
	}
	var r wire.Run
	if err := e.do(http.MethodPost, "/v1/jobs/"+all[0].ID+"/compare", wire.NewRun{}, &r); err != nil {
		t.Fatal(err)
	}
	r = e.awaitRun(r.ID, "ready", isReady)
	if err := e.do(http.MethodPost, "/v1/runs/"+r.ID+"/start", wire.StartRun{Seen: r.Seen}, &r); err != nil {
		t.Fatal(err)
	}
	<-asked
	server.StallConnections() // or the client would get that error as an answer
	close(isGone)
	server.Close()

	run(0, []string{"runs", "cancel", r.ID}, "waiting: ", "If it never comes back, end the run without waiting: filebridge runs cancel "+r.ID+" --give-up")
	if code := e.stop(syscall.SIGTERM); code != 0 {
		t.Fatalf("the engine ended with code %d", code)
	}
	e.launch()
	time.Sleep(time.Second)
	waits := e.awaitRun(r.ID, "waiting", func(r wire.Run) bool { return r.Unanswered != nil })
	if u := waits.Unanswered; u.Deletions != 1 || u.Renames+u.Replacements+u.Copies != 0 || len(u.Servers) != 1 || u.Servers[0] != "NAS" || waits.WaitsSince == nil {
		t.Errorf("the question is about %+v since %v", u, waits.WaitsSince)
	}
	run(1, []string{"jobs", "rm", "Backup"}, "end it without waiting if that server never comes back")
	run(1, []string{"connections", "rm", "--force", nas}, "in_use")
	run(2, []string{"runs", "cancel", r.ID, "--give-up"}, "without a terminal or with --json, add --yes")

	run(0, []string{"runs", "cancel", r.ID, "--give-up", "--yes"}, "cancelled, 1 of 2 steps done, 1 failed", "filebridge runs show "+r.ID)
	run(0, []string{"runs", "show", r.ID}, "old.txt", "nobody knows whether", "backup/"+names.Trash)
	run(0, []string{"jobs", "rm", "Backup"}, "Removed.")
	run(0, []string{"connections", "rm", "--force", nas})
}
