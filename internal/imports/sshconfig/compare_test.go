package sshconfig

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// ssh itself is the judge: "ssh -G" says what it would use for a name. It asks no server for that. Its own files are not
// read, because -F names another one. No file here has a "Match exec", which it would run.
func TestSameAsSSH(t *testing.T) {
	program := findSSH(t)
	c := testConfig(t)
	const files = 200
	dirs := make([]string, files)
	texts := make([]string, files)
	parts := make([]string, files)
	systems := make([]string, files)
	random := rand.New(rand.NewPCG(1, 2))
	for i := range files {
		dirs[i] = t.TempDir()
		texts[i] = randomConfig(random, c.User, 3+random.IntN(14), dirs[i])
		parts[i] = ""
		for _, name := range []string{"part1", "part2"} {
			part := randomConfig(random, c.User, 1+random.IntN(4), "")
			write(t, filepath.Join(dirs[i], name), part)
			parts[i] += "--- " + name + "\n" + part
		}
		// Nobody can give ssh another file for all users. But it reads that one after the file of the user, as if they were one.
		systems[i] = randomConfig(random, c.User, random.IntN(6), dirs[i])
		write(t, filepath.Join(dirs[i], "ssh_config"), systems[i])
		write(t, filepath.Join(dirs[i], "config"), texts[i])
		write(t, filepath.Join(dirs[i], "both"), texts[i]+"\nMatch all\n"+systems[i])
	}
	var compared, refused int
	var mu sync.Mutex
	inParallel(files, func(i int) {
		c, file, more := c, "config", parts[i]
		if i%2 == 1 {
			c.System, file, more = dirs[i], "both", more+"--- for all users\n"+systems[i]
		}
		r, err := read([]byte(texts[i]), c)
		for _, name := range []string{"a", "b", "ab", "A"} {
			theirs, output := askSSH(program, filepath.Join(dirs[i], file), name)
			mu.Lock()
			compared++
			if theirs == nil {
				refused++
			}
			mu.Unlock()
			if ours := err != nil || r.refused; ours != (theirs == nil) {
				t.Errorf("we refuse a line: %v (%v), ssh does: %v (%.300s)\n%s", ours, err, theirs == nil, output, texts[i]+more)
				return
			}
			if theirs == nil {
				return
			}
			compare(t, r, name, theirs, texts[i]+more)
		}
	})
	if compared == refused || refused == 0 {
		t.Errorf("of %d questions, ssh refused %d: these files show nothing", compared, refused)
	}
}

func TestSampleSameAsSSH(t *testing.T) {
	program := findSSH(t)
	data, err := os.ReadFile("testdata/config")
	if err != nil {
		t.Fatal(err)
	}
	c := testConfig(t)
	// Relative names in Include lead to the folder of the user, and ssh finds that without the environment.
	part, err := filepath.Abs("testdata/conf.d")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "Include conf.d", "Include "+part)
	text = strings.ReplaceAll(text, "Include missing", "Include "+part+"/missing")
	text = strings.ReplaceAll(text, `exec "touch ran"`, "user nobody-at-all")
	file := filepath.Join(t.TempDir(), "config")
	write(t, file, text)
	r, err := read([]byte(text), c)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(r.names(), "x.wild", "web2", "V6", "v6", "other") {
		theirs, output := askSSH(program, file, name)
		if theirs == nil {
			t.Fatalf("%s: %s", name, output)
		}
		compare(t, r, name, theirs, name)
	}
}

// ssh refuses a file with a word that it does not know. What it says about its own settings is a part of its words.
func TestWordsOfSSH(t *testing.T) {
	program := findSSH(t)
	file := filepath.Join(t.TempDir(), "config")
	write(t, file, "")
	theirs, output := askSSH(program, file, "a")
	if len(theirs) < 50 {
		t.Fatal(output)
	}
	for word := range theirs {
		if word = strings.ToLower(word); !used[word] && !known[word] && word != "host" {
			t.Errorf("ssh knows %s", word)
		}
	}
}

func compare(t *testing.T, r *reader, name string, theirs map[string][]string, text string) {
	h := r.resolve(name)
	account, _ := r.fill(h.values["user"], h, "r")
	if account == "" {
		account = r.User
	}
	ours := map[string][]string{"hostname": {h.address}, "user": {account}, "port": {h.port}, "identityfile": h.keys, "certificatefile": h.certificates}
	if value := h.values["pubkeyauthentication"]; isNo(value) != isNo(theirs["pubkeyauthentication"][0]) {
		t.Errorf("PubkeyAuthentication of %s: %q, want %q as ssh\n%s", name, value, theirs["pubkeyauthentication"], text)
	}
	for _, key := range []string{"userknownhostsfile", "globalknownhostsfile"} {
		if value := h.values[key]; value != "" && strings.ReplaceAll(value, "\n", " ") != theirs[key][0] {
			t.Errorf("%s of %s: %q, want %q as ssh\n%s", key, name, value, theirs[key], text)
		}
	}
	if alias := h.values["hostkeyalias"]; alias != "" {
		ours["hostkeyalias"] = []string{alias}
	}
	if len(h.keys) == 0 {
		ours["identityfile"] = theirs["identityfile"] // the usual ones, which differ from version to version
	}
	for _, key := range []string{"hostname", "user", "port", "hostkeyalias", "identityfile", "certificatefile"} {
		if !slices.Equal(ours[key], theirs[key]) {
			t.Errorf("%s of %s: %q, want %q as ssh\n%s", key, name, ours[key], theirs[key], text)
		}
	}
	for _, key := range []string{"proxyjump", "proxycommand"} {
		// "none" is not always printed.
		if ours, theirs := set(h.values[key]), len(theirs[key]) > 0 && set(theirs[key][0]); ours != theirs {
			t.Errorf("%s of %s is there: %v, want %v as ssh\n%s", key, name, ours, theirs, text)
		}
	}
}

// aZone is a network interface of this computer. The ssh of macOS takes any other out of an address.
var aZone = sync.OnceValue(func() string {
	all, _ := net.Interfaces()
	for _, each := range all {
		if each.Flags&net.FlagLoopback != 0 {
			return each.Name
		}
	}
	return "eth0"
})

func randomConfig(r *rand.Rand, me string, lines int, dir string) string {
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	var b strings.Builder
	for range lines {
		sep := pick(" ", "=", " = ", "\t", "  ")
		end := pick("\n", "\n", "\r\n", " # note\n", "  \n", " \f\n")
		indent := pick("", "  ", "\t")
		switch r.IntN(15) {
		case 0, 1:
			b.WriteString(pick("Host", "host", "HOST", `"Host"`) + sep + pick("a", "b", "a b", "a*", "?", "*", "!a *", "* !b", `"a" b`, "ab !a*", "A", "*a**b*") + end)
		case 2:
			b.WriteString("Match " + pick("all", "host a", "host a,b", "host x*", "!host a", "originalhost a", "originalhost a user u1", "user u1", "user u*",
				"localuser "+me, "!localuser nobody originalhost b", "host=a", "originalhost !a,*") + end)
		case 3:
			b.WriteString("Match " + pick("final", "final host xa", "!final", "canonical", "canonical all", "final all", "final !host a", "originalhost a final") + end)
		case 4:
			b.WriteString(indent + pick("HostName", "hostname") + sep + pick("x%h", "y", "a", "b.%h", "Y", "2001:db8::1", "fe80::1%%"+aZone()) + end)
		case 5:
			b.WriteString(indent + "User" + sep + pick("u1", "u2", `"q q"`, `"u1"`, `q\ q`) + end)
		case 6:
			b.WriteString(indent + "Port" + sep + pick("1", "2", "0022", "65535") + end)
		case 7: // "ProxyJump none" is not here, because versions of ssh differ in what can come after it
			b.WriteString(indent + "ProxyJump" + sep + pick("j1", "u@j2:22,j3") + end)
		case 8:
			b.WriteString(indent + "ProxyCommand" + sep + pick("nc %h %p", "none", `sh -c "a  b"`) + pick("\n", "\r\n"))
		case 9:
			b.WriteString(indent + "IdentityFile" + sep + pick("~/.ssh/k1", "/k2", `"/with space"`, "none", `/a\ b`, `'/a "b'`) + end)
		case 10:
			b.WriteString(indent + pick("HostKeyAlias", "CertificateFile") + sep + pick("h1", "h2") + end)
		case 11:
			b.WriteString(pick("# comment", "", "   ", "#Host a") + "\n")
		case 12:
			b.WriteString(indent + pick("Compression no", "ServerAliveCountMax=3", "LogLevel INFO", "ForwardAgent no", "PubkeyAuthentication false", "UserKnownHostsFile /a /b",
				"GlobalKnownHostsFile /c /d", "CanonicalizeHostname yes", "CanonicalizeHostname no", "CanonicalDomains none") + end)
		case 13:
			if dir != "" {
				b.WriteString(indent + "Include" + sep + dir + pick("/part1", "/part*", "/part?", "/nothing", "/part2 "+dir+"/part1") + end)
			}
		case 14:
			if r.IntN(12) == 0 {
				b.WriteString(pick("Host", "HostName", "User a b", `User "a`, `Host "a`, "Match", "Match host", "Match all host a", "Match host a foo b", `HostName ""`, "Port", `IdentityFile`, "Hsot a", "  Prot 5") + "\n")
			}
		}
	}
	return b.String()
}

func findSSH(t *testing.T) string {
	if runtime.GOOS == "windows" {
		t.Skip("the files have paths that Windows does not have")
	}
	program, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("there is no ssh here")
	}
	return program
}

// askSSH returns what ssh would use for a name, or nil if it refuses the file.
func askSSH(program, file, name string) (map[string][]string, string) {
	out, err := exec.Command(program, "-T", "-F", file, "-G", name).CombinedOutput()
	if err != nil {
		return nil, string(out)
	}
	all := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		all[key] = append(all[key], value)
	}
	return all, string(out)
}

func inParallel(n int, do func(int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(4, runtime.NumCPU()) {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// testConfig has the user of this computer, whom ssh takes, and reads what a test has written.
func testConfig(t *testing.T) Config {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return Config{Home: "/home/me", User: me.Username, HostName: "here.example", Include: func(pattern string) (map[string][]byte, []string, error) {
		names, err := filepath.Glob(pattern)
		if err != nil {
			return nil, nil, err
		}
		files := map[string][]byte{}
		for _, name := range names {
			if files[name], err = os.ReadFile(name); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", strconv.Quote(name), err)
			}
		}
		return files, names, nil
	}}
}
