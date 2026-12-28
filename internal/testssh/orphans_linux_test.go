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
			var program string
			if _, err := fmt.Sscanf(string(out), "program %s", &program); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			waitForEnd(t, program)
		})
	}
}
