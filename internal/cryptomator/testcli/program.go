// Package testcli opens a vault with cryptomator-cli for tests only. That program is under the AGPL and runs separately from filebridge.
package testcli

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Path skips tests that need the program unless somebody has supplied it on Linux.
func Path(t *testing.T) string {
	t.Helper()
	program := os.Getenv("CRYPTOMATOR_CLI")
	if program == "" || runtime.GOOS != "linux" {
		t.Skip("set CRYPTOMATOR_CLI to the path of cryptomator-cli on Linux")
	}
	return program
}

// WithVault runs use in the folder in which cryptomator-cli shows the vault and waits for the program to close it again.
func WithVault(t *testing.T, vault, passphrase string, use func(mount string)) {
	t.Helper()
	program := Path(t)
	mount := t.TempDir()
	var said bytes.Buffer
	run := exec.Command(program, "unlock", "--password:stdin", "--mounter=org.cryptomator.frontend.fuse.mount.LinuxFuseMountProvider",
		"--mountPoint="+mount, vault)
	run.Stdin, run.Stdout, run.Stderr = strings.NewReader(passphrase+"\n"), &said, &said
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = run.Wait(); close(ended) }()
	isMounted := func() bool {
		all, _ := os.ReadFile("/proc/self/mounts")
		return bytes.Contains(all, []byte(" "+mount+" "))
	}
	defer func() { // Also close the vault when use calls t.Fatal.
		_ = run.Process.Signal(os.Interrupt)
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			_ = run.Process.Kill()
			<-ended
			t.Error("cryptomator-cli did not end")
		}
		if isMounted() {
			_ = exec.Command("fusermount3", "-u", mount).Run()
			t.Error("the vault was still mounted")
		}
	}()
	for begun := time.Now(); !isMounted(); time.Sleep(50 * time.Millisecond) {
		select {
		case <-ended:
			t.Fatalf("cryptomator-cli ended before mounting the vault (%v):\n%s", run.ProcessState, said.String())
		default:
		}
		if time.Since(begun) > 40*time.Second {
			_ = run.Process.Kill()
			<-ended
			t.Fatalf("cryptomator-cli shows nothing after 40 seconds:\n%s", said.String())
		}
	}
	use(mount)
}
