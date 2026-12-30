package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The words that quoteOnWindows has written arrive as they were, in each shell for which it writes them.
func TestQuoteForTheShellsOfWindows(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FILEBRIDGE_TEST_WORDS", "1")
	dir := t.TempDir()
	run := func(program string, args ...string) (words []string) {
		out, err := exec.Command(program, args...).CombinedOutput()
		if err != nil || json.Unmarshal(out, &words) != nil {
			t.Errorf("%s %q: %v\n%s", program, args, err, out)
		}
		return words
	}
	both := []string{`C:\Users\RUNNER~1\x-y`, "with space", "it's", "a&b|c<d>e^f(h);i,j", "100%", "~", "-a.b", "--", "@x", "b=c", "ü [1].txt", "#1", "{x}"}
	// PowerShell 7 doubles a \ at the end itself, so there is one too many. Nothing is right for all three.
	notInTheNew := []string{`C:\with space\`}
	forPowerShell := []string{"a $x", "a`b", "$it's", "$ ‘a’", "“NAS”"}
	line := func(words []string) string {
		text := `"` + program + `"`
		for _, word := range words {
			text += " " + quoteOnWindows(word)
		}
		return text
	}
	script := filepath.Join(dir, "line.cmd")
	if err := os.WriteFile(script, []byte("@chcp 65001 >nul\r\n@"+strings.ReplaceAll(line(slices.Concat(both, notInTheNew)), "%", "%%")+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := run("cmd", "/d", "/c", script), slices.Concat(both, notInTheNew); !slices.Equal(got, want) {
		t.Errorf("cmd: got %q, want %q", got, want)
	}
	all := slices.Concat(both, forPowerShell)
	script = filepath.Join(dir, "line.ps1")
	if err := os.WriteFile(script, []byte("\ufeff& "+line(all)+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"powershell", "pwsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s is not here", shell)
			continue
		}
		if got := run(shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script); !slices.Equal(got, all) {
			t.Errorf("%s: got %q, want %q", shell, got, all)
		}
	}
}
