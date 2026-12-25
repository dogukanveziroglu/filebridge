package testssh

import (
	"fmt"
	"os"
	"os/exec"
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
			var program int
			if _, err := fmt.Sscanf(string(out), "program %d", &program); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
				// Something that has ended can stay in the list of processes until somebody collects it, but
				// without a command. In a container, that is perhaps never.
				if command, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", program)); err != nil || len(command) == 0 {
					break
				}
				if time.Since(start) > 20*time.Second {
					t.Fatal("the program goes on")
				}
			}
		})
	}
}
