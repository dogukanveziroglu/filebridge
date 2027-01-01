//go:build unix

package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/vaults"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// waitingWrites holds the steps of a vault after one of their renames.
type waitingWrites struct {
	vaults.Writes
	after func(m queue.Move)
}

func (w waitingWrites) Move(ctx context.Context, m queue.Move) error {
	err := w.Writes.Move(ctx, m)
	w.after(m)
	return err
}

// TestCancelAnErase cancels "Empty the trash" after all folders are out of reach, and before one of them is deleted. Who does that wants them back.
func TestCancelAnErase(t *testing.T) {
	c, root := newClientOf(t), t.TempDir()
	all := map[string]string{"stays": "x"}
	folders := []string{"a", "b", "c"}
	var sources []wire.Location
	for _, name := range folders {
		all[name+"/file"], all[name+"/deep/file"] = "the file "+name, "the deep file "+name
	}
	at := c.vaultIn(root, all)
	for _, name := range folders {
		sources = append(sources, at(name))
	}
	deleted := c.finished("a deletion", wire.NewTransfer{Operation: wire.OperationDelete, Sources: wire.Sources(sources...)})
	table := c.core.files.vaults.table
	to, moved, reached, goesOn := table.To, new(atomic.Int32), make(chan struct{}), make(chan struct{})
	table.To = func(vault string) vaults.Writes {
		return waitingWrites{to(vault), func(m queue.Move) {
			if strings.Contains(m.To, "/places-") && moved.Add(1) == int32(2*len(folders)) {
				close(reached)
				<-goesOn
			}
		}}
	}
	tr := c.emptiesTrash(at("").Connection)
	<-reached
	c.wants("the cancel", c.ask("POST", "/v1/transfers/"+tr.ID+"/cancel", nil, &tr, false), "")
	close(goesOn)
	var trash wire.Trash
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c.wants("the trash", c.ask("GET", "/v1/trash?connection="+at("").Connection, nil, &trash, false), "")
		left := 0
		for _, e := range trash.Entries {
			if e.Incomplete {
				left++
			}
		}
		if left == 0 && len(trash.Entries) == len(folders) {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("%d of %d folders cannot be put back, although nothing of them is gone", left, len(trash.Entries))
		}
	}
	var back wire.Transfer
	c.wants("the way back", c.ask("POST", "/v1/transfers/"+deleted.ID+"/restore", nil, &back, false), "")
	if back = c.waitsFor(back, "the way back", isOver); back.Files.Done != int64(len(folders)) {
		t.Errorf("the way back: %+v", back.Files)
	}
	now := inVaultNow(t, c.core.files, wire.Location{Connection: wire.LocalID, Path: strings.TrimPrefix(root, "/")}, "open sesame")
	for path, want := range all {
		if now[path] != "file "+want {
			t.Errorf("%s is %q now", path, now[path])
		}
	}
}
