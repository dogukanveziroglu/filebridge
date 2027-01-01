package desktop

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// isDangerous is for Windows, which knows it itself.
func isDangerous(string) bool { return false }

// Booted names the last start of this computer. "": nobody knows.
func Booted() string {
	id, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id))
}

// typesOfPrograms are types that xdg-open hands to something that starts or installs them, or that lead to another place. It goes by the type, and that can
// come from the content: a program for Windows with the name "setup" has one, and Wine starts it although nobody may.
var typesOfPrograms = []string{"application/x-executable", "application/x-pie-executable", "application/x-sharedlib", "application/x-object", "application/x-elf",
	"application/vnd.microsoft.portable-executable", "application/x-ms-dos-executable", "application/x-dosexec", "application/x-msdownload", "application/x-msdos-program", "application/x-msi",
	"application/x-ms-shortcut", "application/x-win-lnk", "application/x-mswinurl", "application/x-java-archive", "application/java-archive", "application/x-jar", "application/x-java",
	"application/java-vm", "application/x-java-jnlp-file", "application/vnd.appimage", "application/x-iso9660-appimage", "application/vnd.debian.binary-package", "application/x-deb",
	"application/x-debian-package", "application/x-rpm", "application/x-redhat-package-manager", "application/vnd.flatpak", "application/vnd.flatpak.ref", "application/vnd.flatpak.repo",
	"application/vnd.snap", "application/x-cd-image", "application/vnd.efi.iso", "application/x-raw-disk-image", "application/x-python-bytecode", "application/hta", "inode/symlink", "inode/directory"}

// typesOfTexts are those of texts that are run or shown.
var typesOfTexts = []string{"application/x-desktop", "application/x-shellscript", "application/x-bat", "application/x-perl", "application/x-php", "application/x-ruby", "application/x-csh",
	"application/javascript", "application/ecmascript", "text/javascript", "text/x-python", "text/x-python3", "text/html", "application/xhtml+xml", "image/svg+xml", "application/xml", "text/xml"}

// tool runs one of the programs that say how the desktop is set. It opens nothing.
func tool(on Session, name string, args ...string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	c := exec.CommandContext(ctx, path, args...)
	c.Env, c.Dir, c.WaitDelay = environment(on), "/", time.Second
	out, err := c.Output()
	return strings.TrimSpace(string(out)), err
}

func openUsual(on Session, file string) error {
	if is, err := tool(on, "xdg-mime", "query", "filetype", file); err == nil {
		is, _, _ = strings.Cut(is, ";")
		switch {
		case slices.Contains(typesOfPrograms, is):
			return errProgram(filepath.Base(file))
		case slices.Contains(typesOfTexts, is):
			return openText(on, file)
		}
	}
	return run(on, "“"+filepath.Base(file)+"”", "xdg-open", file)
}

// openText opens a file in the program that the user has for texts. xdg-open would take the one for the type of this file, such as a browser.
func openText(on Session, file string) error {
	refused := wire.Errorf(wire.CodeCannotOpen, "filebridge opens “%s” only in a text editor, because programs can run or show such a file, and this desktop names none. Choose one for text files in its settings.", filepath.Base(file))
	entry, err := tool(on, "xdg-mime", "query", "default", "text/plain")
	if err != nil || entry == "" {
		return refused
	}
	line, err := lineOf(entry, on)
	if err != nil {
		return refused
	}
	args, isThere := []string{}, false
	for _, arg := range line {
		switch arg {
		case "%f", "%F", "%u", "%U":
			args, isThere = append(args, file), true
		default:
			if !strings.HasPrefix(arg, "%") || len(arg) != 2 { // the other ones are for an icon, a name and what is not used any more
				args = append(args, strings.ReplaceAll(arg, "%%", "%"))
			}
		}
	}
	if !isThere {
		args = append(args, file)
	}
	if len(args) < 2 {
		return refused
	}
	return run(on, "the text editor", args[0], args[1:]...)
}

func showFolder(on Session, file string) error {
	return run(on, "the folder", "xdg-open", filepath.Dir(file))
}

// run starts a program that goes on when the engine ends. If systemd has started the engine, it ends everything in the same unit together with it, as for an
// update, and what was not saved would be lost. So the program gets a unit of its own.
func run(on Session, what, name string, args ...string) error {
	path, err := exec.LookPath(name)
	if err != nil {
		return wire.Errorf(wire.CodeCannotOpen, "%s cannot be opened, because this computer has no %s", what, filepath.Base(name))
	}
	line := append([]string{path}, args...)
	if os.Getenv("INVOCATION_ID") != "" {
		if scope, err := exec.LookPath("systemd-run"); err == nil {
			// Newer ones put the values of variables into names such as "${HOME}.txt". Those before version 254 never do that, and do not know the option.
			for _, how := range [][]string{{"--user", "--scope", "--quiet", "--expand-environment=no", "--"}, {"--user", "--scope", "--quiet", "--"}} {
				if _, err := tool(on, "systemd-run", append(slices.Clone(how), "true")...); err == nil { // where that does not work, the program would not start
					line = slices.Concat([]string{scope}, how, line)
					break
				}
			}
		}
	}
	c := exec.Command(line[0], line[1:]...)
	c.Env = environment(on)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return start(c, what)
}

var errNoLine = errors.New("no program can be started from this entry")

// lineOf returns what the entry of a program says how it is started, in its parts.
func lineOf(entry string, on Session) ([]string, error) {
	if strings.ContainsAny(entry, "/\n") || !strings.HasSuffix(entry, ".desktop") {
		return nil, errNoLine
	}
	get := func(name string) string {
		if value := on[name]; value != "" {
			return value
		}
		return os.Getenv(name)
	}
	folders := []string{get("XDG_DATA_HOME")}
	if home, err := os.UserHomeDir(); folders[0] == "" && err == nil {
		folders[0] = filepath.Join(home, ".local/share")
	}
	shared := get("XDG_DATA_DIRS")
	if shared == "" {
		shared = "/usr/local/share:/usr/share"
	}
	folders = append(folders, filepath.SplitList(shared)...)
	for _, folder := range folders {
		if !filepath.IsAbs(folder) {
			continue
		}
		// Of "kde-kate.desktop", kde can also be a folder.
		for name, rest := entry, ""; ; {
			if line, err := readLine(filepath.Join(folder, "applications", name)); !errors.Is(err, os.ErrNotExist) {
				return line, err
			}
			before, after, ok := strings.Cut(strings.TrimPrefix(name, rest), "-")
			if !ok {
				break
			}
			rest += before + "/"
			name = rest + after
		}
	}
	return nil, errNoLine
}

func readLine(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	line, isIn := "", false
	for lines := bufio.NewScanner(f); lines.Scan(); {
		text := strings.TrimSpace(lines.Text())
		if strings.HasPrefix(text, "[") {
			isIn = text == "[Desktop Entry]"
			continue
		}
		name, value, _ := strings.Cut(text, "=")
		switch strings.TrimSpace(name) {
		case "Exec":
			if isIn && line == "" {
				line = strings.TrimSpace(value)
			}
		case "Terminal", "Hidden":
			if isIn && strings.TrimSpace(value) == "true" { // such as vim, which needs a window of its own
				return nil, errNoLine
			}
		}
	}
	return split(line)
}

// split splits the line of an entry by the rules for them: a part in quotes is one, and a backslash stands before a character in them.
func split(line string) (parts []string, err error) {
	line = strings.ReplaceAll(line, `\\`, `\`) // the rule for every value comes first
	part, isPart, isQuoted := "", false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '"':
			isQuoted, isPart = !isQuoted, true
		case isQuoted && c == '\\' && i+1 < len(line):
			i++
			part += string(line[i])
		case c == ' ' && !isQuoted:
			if isPart {
				parts = append(parts, part)
			}
			part, isPart = "", false
		default:
			part, isPart = part+string(c), true
		}
	}
	if isPart {
		parts = append(parts, part)
	}
	if isQuoted || len(parts) == 0 {
		return nil, errNoLine
	}
	return parts, nil
}
