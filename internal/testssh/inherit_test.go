//go:build unix

package testssh

import (
	"os/exec"
	"strconv"
	"syscall"
	"testing"
)

func TestCloseOthers(t *testing.T) {
	number, err := syscall.Dup(1) // which every program inherits
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(number) }()
	has := func(prepare func(*exec.Cmd)) bool {
		c := exec.Command("/bin/sh", "-c", `[ -e "/dev/fd/$0" ] && echo yes || echo no`, strconv.Itoa(number))
		prepare(c)
		out, err := c.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out) == "yes\n"
	}
	if !has(func(*exec.Cmd) {}) {
		t.Error("the program does not have the file, so this test proves nothing")
	}
	if has(closeOthers) {
		t.Error("the program has inherited the file")
	}
}
