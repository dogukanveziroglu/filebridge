package volume

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dogukanveziroglu/filebridge/internal/state"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file is about what an engine leaves behind if it does not end in order. See docs/design/volumes.md, section 6.

// record is the content of mounts.json: an engine, and the numbers of its mounts.
type record struct {
	engine
	Mounts []recorded `json:"mounts"`
}

type recorded struct {
	Volume string `json:"volume"`
	Number uint32 `json:"number"`
}

// engine tells one process from all others. The system gives its id and the numbers of its mounts to somebody else some time, and always
// after a restart, and then the file must not lead to the mount of another program.
type engine struct {
	Boot    string `json:"boot"` // which start of the computer
	PID     int    `json:"pid"`
	Started string `json:"started"` // when the process has begun, in the clock of the kernel
}

// processes is where the system shows the processes. Tests have a folder of their own, and what they have begun can still look there when they
// end.
var processes atomic.Pointer[string]

func processesAt() string {
	if folder := processes.Load(); folder != nil {
		return *folder
	}
	return "/proc"
}

// asksSystem reports whether there is no such folder, but calls for the same, as on macOS.
func asksSystem() bool { return processes.Load() == nil && bootOfSystem() != "" }

// thisEngine is empty on a system that does not say it. There is nothing that could be left behind there either.
func thisEngine() engine {
	boot, started := thisBoot(), startOf(os.Getpid())
	if boot == "" || started == "" {
		return engine{}
	}
	return engine{Boot: boot, PID: os.Getpid(), Started: started}
}

func thisBoot() string {
	if asksSystem() {
		return bootOfSystem()
	}
	id, _ := os.ReadFile(processesAt() + "/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id))
}

func startOf(pid int) string {
	if asksSystem() {
		return startInSystem(pid)
	}
	stat, _ := os.ReadFile(fmt.Sprintf("%s/%d/stat", processesAt(), pid))
	// The second field is the name of the program in brackets, and can have anything in it.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	const started = 22 - 3 // the fields count from 1, and the first two are gone
	if len(fields) <= started {
		return ""
	}
	return fields[started]
}

// isEnding reports whether the process is still there, was ended with KILL and cannot end, because one of its threads waits for a mount
// that only this process serves. The signal is pending for that thread as long as it waits, and never for one of an engine that lives.
func (e engine) isEnding() bool {
	if e.PID == 0 || startOf(e.PID) != e.Started {
		return false
	}
	if asksSystem() {
		return isEndingInSystem(e.PID)
	}
	threads, _ := filepath.Glob(fmt.Sprintf("%s/%d/task/*/status", processesAt(), e.PID))
	return slices.ContainsFunc(threads, func(path string) bool {
		status, _ := os.ReadFile(path)
		_, pending, _ := strings.Cut(string(status), "\nSigPnd:")
		pending, _, _ = strings.Cut(pending, "\n")
		signals, err := strconv.ParseUint(strings.TrimSpace(pending), 16, 64)
		const kill = 1 << (9 - 1)
		return err == nil && signals&kill != 0
	})
}

// readRecord returns what the last engine has written, if this is still the same start of the computer.
func readRecord(path string) record {
	var r record
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &r) != nil || r.Boot == "" || r.Boot != thisBoot() {
		return record{}
	}
	return r
}

// isFromAnotherBoot reports whether the computer was started again since the last engine has written its file. Then every program that had
// files open there has ended.
func isFromAnotherBoot(path string) bool {
	var r record
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, &r) == nil && r.Boot != "" && thisBoot() != "" && r.Boot != thisBoot()
}

// writeRecord replaces the file at once, so that nobody reads half of it. Without mounts there is none.
func writeRecord(path string, r record) error {
	if len(r.Mounts) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	next := path + ".tmp" // only the engine with the lock writes here
	if err := os.WriteFile(next, data, 0o600); err != nil {
		return err
	}
	return os.Rename(next, path)
}

// FreeDead ends the mounts of an engine that cannot end, if mounts.json names one, and says whether it has done that. Whoever finds the
// lock of the engine taken calls it, and then tries the lock again.
func FreeDead(mounts string, front Front) bool {
	r := readRecord(mounts)
	if len(r.Mounts) == 0 || !r.isEnding() {
		return false
	}
	numbers := make([]uint32, len(r.Mounts))
	for i, m := range r.Mounts {
		numbers[i] = m.Number
	}
	front.Abort(numbers)
	return true
}

// Leftover is what a crash has left of a volume, and what nobody could take away yet.
type Leftover struct {
	Warning string
	Number  uint32 // of the mount, or 0. If a folder above it has another name by now, only this finds it.
}

// CleanUp takes away what a crash has left, before the queue begins, and returns what stays, by the id of the volume. It looks
// at all places: if the system was slow, a mount can also have come after the engine had given it up.
func CleanUp(ctx context.Context, db *state.DB, mounts string, front Front) (stays map[string]Leftover, err error) {
	left, err := readRows(ctx, db, "")
	if err != nil || len(left) == 0 {
		return nil, err
	}
	numbers := map[string]uint32{}
	for _, m := range readRecord(mounts).Mounts {
		numbers[m.Volume] = m.Number // the last one: the others were taken away already, and only a program still has files open there
	}
	ctx, cancel := context.WithTimeout(ctx, placeLimit)
	defer cancel()
	warnings := make([]string, len(left))
	var working sync.WaitGroup
	for i, r := range left {
		working.Go(func() {
			ended := make(chan error, 1)
			go func() { ended <- front.CleanUp(r.place, numbers[r.id]) }()
			var problem error
			select {
			case problem = <-ended:
			case <-ctx.Done():
				problem = wire.Errorf(wire.CodeRemoteTimeout, "the system does not answer")
			}
			// Another engine that is still at work there is the reason why the volume stays off, see Open.
			if problem != nil && wire.CodeOf(problem) != wire.CodeInUse {
				warnings[i] = fmt.Sprintf("The last engine has left the folder %s of “%s” behind, and it cannot be taken away: %s", r.place, r.name, reasonOf(problem).Message)
			}
		})
	}
	working.Wait()
	stays = map[string]Leftover{}
	for i, r := range left {
		if warnings[i] != "" {
			stays[r.id] = Leftover{warnings[i], numbers[r.id]}
		}
	}
	return stays, nil
}

// fronts are those of this engine that have not ended, also after their volume was unmounted: a program can still have files open there.
type fronts struct {
	path string

	mu  sync.Mutex
	all []recorded
}

// begin forgets those of the last engine, but not what nobody could take away: the next one has to find that too.
func (f *fronts) begin(left map[string]Leftover) error {
	return f.change(func() {
		for volume, l := range left {
			if l.Number != 0 {
				f.all = append(f.all, recorded{volume, l.Number})
			}
		}
	})
}

func (f *fronts) add(volume string, number uint32) error {
	return f.change(func() { f.all = append(f.all, recorded{volume, number}) })
}

func (f *fronts) remove(volume string, number uint32) error {
	return f.change(func() {
		// Only the first one: the kernel can have given the number to the next mount of this volume already.
		if i := slices.Index(f.all, recorded{volume, number}); i >= 0 {
			f.all = slices.Delete(f.all, i, i+1)
		}
	})
}

// isOfAnother reports whether another volume has a number too, so the one that had it first is away.
func (f *fronts) isOfAnother(volume string, number uint32) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.all, func(r recorded) bool { return r.Number == number && r.Volume != volume })
}

func (f *fronts) change(how func()) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	how()
	me := thisEngine()
	if f.path == "" || me.PID == 0 {
		return nil
	}
	return writeRecord(f.path, record{me, f.all})
}

// reasonOf is an error as clients see it.
func reasonOf(err error) *wire.ErrorPayload {
	e, ok := errors.AsType[*wire.Error](err)
	if !ok {
		return &wire.ErrorPayload{Code: wire.CodeInternal, Message: cmp.Or(err.Error(), "an unexpected error")}
	}
	return &wire.ErrorPayload{Code: e.Code, Message: e.Message, Retryable: e.Code.Retryable(), Details: e.Details}
}
