package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestVersion(t *testing.T) {
	r := runWith(t, os.Stdin, "version")
	contains(t, "version", r.out, "filebridge 0.0.0-dev\n", "\nWith:   rclone v", " and Go 1.")
	var b build
	if r := runWith(t, os.Stdin, "version", "--json"); json.Unmarshal([]byte(r.out), &b) != nil || b.Version != "0.0.0-dev" || b.Rclone == "" || b.System == "" {
		t.Errorf("--json: %+v", r)
	}
}

func TestLicences(t *testing.T) {
	for _, name := range []string{"licences", "licenses"} {
		if r := runWith(t, os.Stdin, name); r.code != exitOK || !strings.Contains(r.out, "github.com/cloudsoda/sddl") {
			t.Errorf("%s: %d %.300s %s", name, r.code, r.out, r.errOut)
		}
	}
}

func TestCompletion(t *testing.T) {
	for shell, want := range map[string]string{"bash": "__start_filebridge()", "zsh": "#compdef filebridge", "fish": "complete -c filebridge", "powershell": "Register-ArgumentCompleter -CommandName 'filebridge'"} {
		if r := runWith(t, os.Stdin, "completion", shell); r.code != exitOK || !strings.Contains(r.out, want) {
			t.Errorf("%s: %d %.200s %s", shell, r.code, r.out, r.errOut)
		}
	}
	// fish gives the words to the script without their quotes, and the script runs them. Without new quotes, it runs what is in the name of a file.
	contains(t, "fish", runWith(t, os.Stdin, "completion", "fish").out, "    set -l args (commandline -opc)\n", "\n    set args (string escape -- $args)\n", "eval $requestComp")
	contains(t, "help", runWith(t, os.Stdin, "completion", "--help").out, "autoload -U compinit && compinit; source <(filebridge completion zsh)\n", "bash also needs the package bash-completion")
	if r := runWith(t, os.Stdin, "completion", "csh"); r.code != exitUsage {
		t.Errorf("csh: %+v", r)
	}
	// What the shells ask. It needs no engine.
	contains(t, "commands", runWith(t, os.Stdin, "__complete", "engine", "").out, "at-sign-in\t", "stop\t", "!guard")
}

// The page of the manual has every command that a person can use, with its options.
func TestManual(t *testing.T) {
	page := runWith(t, os.Stdin, "manual").out
	contains(t, "page", page, `.TH FILEBRIDGE 1 "`, `" "filebridge 0.0.0\-dev"`, "\n.SH EXIT STATUS\n", "\n.B 6\nEverything is paused, ", "\n.SH FILES\n", "!guard", "!filebridge manual", `\-\-home`)
	var look func(c *cobra.Command)
	look = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" {
			return
		}
		// Whoever writes a script reads there with which codes it has to count.
		if c.Flags().Lookup("give-up-after") != nil && !strings.Contains(c.Long, " 6 if everything is paused") && !strings.Contains(c.Long, aboutWaitingInAPause) && !strings.Contains(c.Long, `exit codes are those of "filebridge compare"`) {
			t.Errorf("the help of %q does not say how it ends in a pause", c.CommandPath())
		}
		if !c.HasSubCommands() && !strings.Contains(page, "\n.SS "+roff(c.CommandPath())) {
			t.Errorf("%q is not on the page", c.CommandPath())
		}
		for _, sub := range c.Commands() {
			look(sub)
		}
	}
	root := new(app).rootCommand()
	for _, c := range root.Commands() {
		look(c)
	}
	// A line of a text that begins with a point or a quote would be a command to the program that shows the page.
	known := regexp.MustCompile(`(?m)^\.(TH|SH|SS|PP|TP|B|I|nf|fi)\b`)
	for line := range strings.Lines(page) {
		if strings.HasPrefix(line, "'") || strings.HasPrefix(line, ".") && !known.MatchString(line) {
			t.Errorf("a strange line: %q", line)
		}
	}
	if got := roff(".a\n'b\\n --c"); got != "\\&.a\n\\(aqb\\en \\-\\-c" {
		t.Errorf("roff: %q", got)
	}
}
