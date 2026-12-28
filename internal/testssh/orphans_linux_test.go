package testssh

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ending is set in a process that is a run of tests itself. It says how that ends.
const ending = "FILEBRIDGE_TEST_ENDING"

func TestEndWithTests(t *testing.T) {
	if how := os.Getenv(ending); how != "" {
		c := exec.Command("sleep", "300")
		EndWithTests(c)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		fmt.Println("program", c.Process.Pid)
		switch how {
		case "a panic":
			panic("this is only a test")
		case "a signal":
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
		time.Sleep(time.Minute)
	}
	for _, how := range []string{"a panic", "a signal", "the time limit"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			tests := exec.Command(os.Args[0], "-test.run=^TestEndWithTests$", "-test.timeout=1s")
			tests.Env = append(os.Environ(), ending+"="+how)
			out, err := tests.Output()
			if err == nil {
				t.Error("the tests have passed")
			}
			var program string
			if _, err := fmt.Sscanf(string(out), "program %s", &program); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			waitForEnd(t, program)
		})
	}
}

// A program can start another one and end without it. KillTests has to know that too, or it would not notice that it goes on.
func TestKillTestsKnowsWhatWasLeftAlone(t *testing.T) {
	KillTests(t, func(kill func()) {
		c := exec.Command("sleep", "300")
		EndWithTests(c)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("sh", "-c", "sleep 300 >/dev/null 2>&1 & echo $!").Output()
		if err != nil {
			t.Fatal(err)
		}
		alone, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatal(err)
		}
		found := programsBelow(t, os.Getpid())
		_ = syscall.Kill(alone, syscall.SIGKILL) // nothing else ends it
		if !slices.Contains(found, c.Process.Pid) || !slices.Contains(found, alone) {
			t.Fatalf("got %v, want %d and %d", found, c.Process.Pid, alone)
		}
		kill()
	})
}
