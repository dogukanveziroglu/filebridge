package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dogukanveziroglu/filebridge/internal/engine"
	"github.com/dogukanveziroglu/filebridge/internal/licences"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
)

// build is what this program was made from.
type build struct {
	Version string `json:"version"`
	// Commit and Date are "" if it was not built in the repository. The date is that of the commit.
	Commit string `json:"commit"`
	Date   string `json:"date"`
	// IsChanged is true if the source had changes that are in no commit.
	IsChanged bool   `json:"changed"`
	Rclone    string `json:"rclone"`
	Go        string `json:"go"`
	System    string `json:"system"`
}

func thisBuild() build {
	b := build{Version: engine.Version, Rclone: rcl.Version(), Go: strings.TrimPrefix(runtime.Version(), "go"), System: runtime.GOOS + "/" + runtime.GOARCH}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				b.Commit = s.Value
			case "vcs.time":
				b.Date = s.Value
			case "vcs.modified":
				b.IsChanged = s.Value == "true"
			}
		}
	}
	return b
}

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the version of this program, and what it was built from",
		Long: `Show the version of this program, and what it was built from. An engine that runs can be an
older one; "filebridge status" shows that.`,
		Args: usage(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			b := thisBuild()
			if a.json {
				return a.encode(b)
			}
			say(a.out, "filebridge %s\n", b.Version)
			if b.Commit != "" {
				date := b.Date
				if t, err := time.Parse(time.RFC3339, b.Date); err == nil {
					date = t.UTC().Format("2006-01-02")
				}
				changed := ""
				if b.IsChanged {
					changed = ", with changes that are in no commit"
				}
				say(a.out, "Commit: %s of %s%s\n", b.Commit, date, changed)
			}
			say(a.out, "With:   rclone %s and Go %s, for %s\n", b.Rclone, b.Go, b.System)
			return nil
		},
	}
}

func (a *app) licencesCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "licences",
		Aliases: []string{"licenses"},
		Short:   "Show the software of others in this program, with its licences",
		Long: `Show the software of others in this program, with the whole texts of its licences. They are long:
"filebridge licences | less" shows them page by page.`,
		Args: usage(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			text, isWhole, err := licences.Text()
			if err != nil {
				return fmt.Errorf("cannot read the licences in this program: %w", err)
			}
			if a.json {
				return a.encode(struct {
					Text    string `json:"text"`
					IsWhole bool   `json:"whole"`
				}{text, isWhole})
			}
			_, err = io.WriteString(a.out, text) // it is a part of this program
			return err
		},
	}
}

// shells are those for which there are completions, and what loads them in each one until it ends.
var shells = map[string]string{
	"bash":       "source <(filebridge completion bash)",
	"zsh":        "autoload -U compinit && compinit; source <(filebridge completion zsh)", // a Mac does not turn completions on by itself
	"fish":       "filebridge completion fish | source",
	"powershell": "filebridge completion powershell | Out-String | Invoke-Expression",
}

func (a *app) completionCommand() *cobra.Command {
	var long strings.Builder
	long.WriteString("Print what lets your shell complete the commands and options of filebridge with the Tab key. The\npackages for Linux and Homebrew bring it with them. Otherwise, put the line of your shell into the file\nthat it reads at its start:\n\n")
	names := []string{"bash", "zsh", "fish", "powershell"}
	for _, name := range names {
		fmt.Fprintf(&long, "  %-11s %s\n", name, shells[name])
	}
	long.WriteString("\nbash also needs the package bash-completion of your system.\n")
	return &cobra.Command{
		Use:       "completion bash|zsh|fish|powershell",
		Short:     "Let your shell complete commands and options",
		Long:      strings.TrimSuffix(long.String(), "\n"),
		ValidArgs: names,
		Args:      usage(cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs)),
		RunE: func(cmd *cobra.Command, args []string) error {
			root := cmd.Root()
			switch args[0] {
			case "bash":
				return root.GenBashCompletionV2(a.out, true)
			case "zsh":
				return root.GenZshCompletion(a.out)
			case "fish":
				return fishCompletion(root, a.out)
			default:
				return root.GenPowerShellCompletionWithDesc(a.out)
			}
		},
	}
}

// fishWords is how the script that cobra makes for fish reads the words before the cursor: without their quotes. Then it runs them as a command.
const fishWords = "    set -l args (commandline -opc)\n"

// fishCompletion is that script with the quotes put back. Otherwise the Tab key runs what is in the name of a file, such as "(command).txt".
func fishCompletion(root *cobra.Command, out io.Writer) error {
	var made strings.Builder
	if err := root.GenFishCompletion(&made, true); err != nil {
		return err
	}
	before, after, isFound := strings.Cut(made.String(), fishWords)
	if !isFound {
		return errors.New("the completion for fish cannot be made safe, because cobra has changed it")
	}
	_, err := io.WriteString(out, before+fishWords+"    set args[1] (string replace -r -- '^~(?=/)' $HOME $args[1])\n    set args (string escape -- $args)\n"+after)
	return err
}

// manualCommand prints the page for "man filebridge", which only a package needs.
func (a *app) manualCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "manual",
		Short:  "Print the page of the manual, for those who make a package",
		Hidden: true,
		Args:   usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			b := thisBuild()
			date, _, _ := strings.Cut(b.Date, "T")
			_, err := io.WriteString(a.out, manual(cmd.Root(), cmp.Or(date, "no date"), b.Version))
			return err
		},
	}
}

// manual writes the help of all commands as one page: https://man7.org/linux/man-pages/man7/man.7.html
func manual(root *cobra.Command, date, version string) string {
	var out strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	// as shows a text line by line, as the help has it.
	as := func(text string) {
		line(".nf")
		line("%s", roff(strings.Trim(text, "\n")))
		line(".fi")
	}
	line(`.TH FILEBRIDGE 1 "%s" "filebridge %s"`, date, roff(version))
	line(".SH NAME\nfilebridge \\- %s", roff(strings.ToLower(root.Short[:1])+root.Short[1:]))
	line(".SH SYNOPSIS\n.B filebridge\n.I COMMAND\n[ARGUMENT...] [OPTION...]")
	line(".SH DESCRIPTION")
	line("%s", roff("filebridge moves, copies, saves and shows files over SFTP, FTP, SMB, WebDAV and S3, at online services and on this computer. An engine in the background does the work. "+
		"The commands here talk to it, and so do its screens in the browser."))
	line(".SH EXAMPLES")
	as(root.Example)
	line(".SH OPTIONS\nThese are for all commands.")
	as(root.PersistentFlags().FlagUsages())
	line(".SH COMMANDS")
	var write func(c *cobra.Command)
	write = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" {
			return
		}
		if c.Runnable() && !c.HasSubCommands() {
			line(".SS %s", roff(strings.TrimSuffix(c.UseLine(), " [flags]")))
			as(cmp.Or(c.Long, c.Short+"."))
			if flags := c.LocalNonPersistentFlags(); flags.HasAvailableFlags() {
				line(".PP\nOptions:")
				as(flags.FlagUsages())
			}
			if c.Example != "" {
				line(".PP\nExamples:")
				as(c.Example)
			}
		}
		for _, sub := range c.Commands() {
			write(sub)
		}
	}
	for _, c := range root.Commands() {
		write(c)
	}
	line(".SH EXIT STATUS")
	for code, meaning := range []string{exitOK: "Everything was done.", exitError: "Something has failed, or was stopped or cancelled.", exitUsage: "The command was written in a wrong way.",
		exitAlreadyRunning: "An engine runs already.", exitSkipped: "Nothing has failed, but something was left out.", exitGaveUp: "The time of --give-up-after was over before the end.",
		exitPaused: "Everything is paused, and the work goes on by itself after that."} {
		line(".TP\n.B %d\n%s", code, roff(meaning))
	}
	line(".SH ENVIRONMENT\n.TP\n.B FILEBRIDGE_HOME\nThe folder for all files of the engine, if --home is not given.")
	line(".SH FILES")
	line("%s", roff("Without --home, the connections are in ~/.config/filebridge and what the engine knows about transfers, and what was not sent yet, in ~/.local/state/filebridge. "+
		"On a Mac, both are in ~/Library/Application Support/filebridge. The key of the connections is in the keyring of the desktop, or in the file that you have named with “filebridge init”. "+
		"No update and no removal of the program deletes any of that."))
	return out.String()
}

// roff protects a text from the program that shows the page.
func roff(text string) string {
	text = strings.NewReplacer(`\`, `\e`, "-", `\-`, "'", `\(aq`, "`", "\\(ga", "^", `\(ha`, "~", `\(ti`, "“", `\(lq`, "”", `\(rq`).Replace(text)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, ".") {
			lines[i] = `\&` + line
		}
	}
	return strings.Join(lines, "\n")
}
