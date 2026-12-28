package testssh

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// EndWithTests lets the system end a program that a test starts as soon as the tests are gone. It has to come
// before Start, and after anything else that changes c.SysProcAttr.
//
// When tests reach their time limit, panic or are killed, nothing of what they wanted to clean up is cleaned
// up. An engine or a server would then go on for ever. Only Linux can prevent that.
func EndWithTests(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

// killed is set in the run of tests that KillTests kills.
const killed = "FILEBRIDGE_TEST_KILLED"

// KillTests runs the calling test once more, as tests of its own. There, begin starts programs and then calls kill,
// which ends these tests as a crash would, with nothing cleaned up. If one of the programs goes on, that is an error.
func KillTests(t *testing.T, begin func(kill func())) {
	t.Helper()
	if os.Getenv(killed) != "" {
		// What a program leaves alone at its end belongs to these tests then, and not to the system. So it is in the list below.
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		begin(func() {
			fmt.Println("\nprograms", programsBelow(t, os.Getpid()))
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		})
		t.Fatal("nobody has killed the tests")
	}
	// Not t.TempDir, because the path would be too long for the sockets below it.
	folder, err := os.MkdirTemp("", "killed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	tests := exec.Command(os.Args[0], "-test.v", "-test.run=^"+strings.ReplaceAll(t.Name(), "/", "$/^")+"$")
	tests.Env = append(os.Environ(), killed+"=1", "TMPDIR="+folder)
	tests.WaitDelay = time.Second // a program that goes on can keep the output open
	EndWithTests(tests)
	out, err := tests.CombinedOutput()
	if err == nil && strings.Contains(string(out), "--- SKIP: "+t.Name()+" ") {
		t.Skipf("%s", out)
	}
	_, list, _ := strings.Cut(string(out), "\nprograms [")
	list, _, isKilled := strings.Cut(list, "]\n")
	programs := strings.Fields(list)
	if !isKilled || len(programs) == 0 {
		t.Fatalf("the tests have started nothing: %v\n%s", err, out)
	}
	waitForEnd(t, programs...)
}

// programsBelow returns the programs that a process has started, and those that these have started.
func programsBelow(t *testing.T, process int) (found []int) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	below := map[int][]int{}
	for _, entry := range entries {
		id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, _ := os.ReadFile("/proc/" + entry.Name() + "/stat")
		// The name of the program is in brackets and can have any character.
		var state string
		var above int
		if _, err := fmt.Sscan(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), &state, &above); err == nil {
			below[above] = append(below[above], id)
		}
	}
	found = below[process]
	for i := 0; i < len(found); i++ {
		found = append(found, below[found[i]]...)
	}
	return found
}

// waitForEnd fails if one of these programs goes on. What has ended can stay in the list of processes until somebody
// collects it, but without a command. In a container, that is perhaps never.
func waitForEnd(t *testing.T, programs ...string) {
	t.Helper()
	start := time.Now()
	for _, program := range programs {
		for ; ; time.Sleep(10 * time.Millisecond) {
			command, err := os.ReadFile("/proc/" + program + "/cmdline")
			if err != nil || len(command) == 0 {
				break
			}
			if time.Since(start) > 20*time.Second {
				t.Errorf("program %s goes on without the tests: %q", program, command)
				break
			}
		}
	}
}
