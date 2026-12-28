package sshconfig

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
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

// ssh starts itself for the next server on the way. Here each of these calls is made with -G, so nothing is started and no
// server is asked, and what ssh would use must be what we have.
func TestWaySameAsSSH(t *testing.T) {
	program := findSSH(t)
	c := testConfig(t)
	random := rand.New(rand.NewPCG(3, 4))
	const files = 300
	texts := make([]string, files)
	dir := t.TempDir()
	key := filepath.Join(dir, "k1") // ssh passes over one that is not there
	write(t, key, "")
	for i := range files {
		texts[i] = randomWays(random, key)
		write(t, filepath.Join(dir, strconv.Itoa(i)), texts[i])
	}
	var mu sync.Mutex
	lengths, circles, programs := map[int]int{}, 0, 0
	inParallel(files, func(i int) {
		r, err := read([]byte(texts[i]), c)
		if err != nil {
			t.Error(err)
			return
		}
		all, _, err := Read([]byte(texts[i]), c)
		if err != nil {
			t.Error(err)
			return
		}
		for _, name := range []string{"a", "b", "c"} {
			chain, _, problem := r.chain(hop{name: name})
			if problem == "" && slices.Contains(r.names(), name) {
				sameServers(t, r, chain, all, name, texts[i])
			}
			length, circle := followSSH(t, program, filepath.Join(dir, strconv.Itoa(i)), r, chain, name, texts[i])
			isProgram := strings.Contains(problem, "ProxyCommand")
			mu.Lock()
			if circle {
				circles++
			} else if isProgram {
				programs++
			} else {
				lengths[length]++
			}
			mu.Unlock()
			if circle != (problem != "" && !isProgram) || !circle && length != len(chain) {
				t.Errorf("%s: a way of %d servers (%q), and with ssh of %d (in a circle: %v)\n%s", name, len(chain), problem, length, circle, texts[i])
			}
		}
	})
	if lengths[1] < 50 || lengths[2] < 50 || lengths[3] < 10 || lengths[4] == 0 || circles < 50 || programs < 20 {
		t.Errorf("these files show little: lengths %v, circles %d, programs %d", lengths, circles, programs)
	}
}

// sameServers follows the way from one connection to the next. Several names can share one, but only if nothing differs.
func sameServers(t *testing.T, r *reader, chain []hop, all []found.Connection, key, text string) {
	for n, to := range chain {
		i := slices.IndexFunc(all, func(c found.Connection) bool { return c.Key == key })
		if i < 0 {
			t.Errorf("server %d on the way to %s has no connection %q\n%s", n, chain[0].name, key, text)
			return
		}
		got, want := all[i], r.connection(to, key, all[i].Type, all[i].Through)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("server %d on the way to %s is %+v, want %+v\n%s", n, chain[0].name, got, want, text)
		}
		key = got.Through
	}
	if key != "" {
		t.Errorf("the way to %s goes on over %q\n%s", chain[0].name, key, text)
	}
}

// What one ProxyJump means, and which ones ssh refuses. Versions of ssh differ in what they make of a comment behind it.
func TestJumpSameAsSSH(t *testing.T) {
	program := findSSH(t)
	file := filepath.Join(t.TempDir(), "config")
	for _, value := range []string{
		"gate", "u@gate", "u@v@gate:22", "gate:", "gate:ssh", "a,b", "a, b", "a ,b", "none,b", "a,none", "u@a:1,v@b:2", "= gate",
		"[2001:db8::1]:22", "[2001:db8::1]", "[h]:22", "ssh://u@h:22", "ssh://u@h:22/", "ssh://u@h/", "ssh://h", "ssh://u%41@h", "ssh://u;x=y@h", "ssh://a,ssh://b:3", "ssh://h_x",
		`"gate"`, `'a',b`, "%r@gate", "gate%h",
		"a,,b", ",a", "a,", "@h", "h:0", "h:70000", "h:x", "h/2222", "2001:db8::1", "x%h:%p", "[h]x", "[h", "ssh://u@h/x", "ssh://[2001:db8::1]:22", "SSH://h", "ssh://@h", "ssh://%h", "ssh://a,ssh://b/x",
	} {
		text := "Host nas\nProxyJump " + value + "\n"
		write(t, file, text)
		r, err := read([]byte(text), testConfig(t))
		if err != nil {
			t.Fatal(err)
		}
		theirs, output := askSSH(program, file, "nas")
		if r.refused != (theirs == nil) {
			t.Errorf("%s: we refuse it: %v, ssh does: %v (%s)", value, r.refused, theirs == nil, output)
		}
		if theirs == nil {
			if w := r.resolve(hop{name: "nas"}).way; w.problem == "" {
				t.Errorf("%s: ssh refuses it, and we have %+v", value, w)
			}
			continue
		}
		before, last := "", r.lines[1].args[0]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			before, last = last[:i+1], last[i+1:]
		}
		to, _ := readJump(last)
		ours := to.name
		if strings.Contains(ours, ":") {
			ours = "[" + ours + "]"
		}
		if to.user != "" {
			ours = to.user + "@" + ours
		}
		if to.port != "" {
			ours += ":" + to.port
		}
		if want := theirs["proxyjump"]; len(want) != 1 || before+ours != want[0] {
			t.Errorf("%s: %q, want %q as ssh", value, before+ours, want)
		}
	}
}

// followSSH compares each server of a way, and returns the number of servers on that of ssh.
func followSSH(t *testing.T, program, file string, r *reader, chain []hop, name, text string) (length int, circle bool) {
	words := []string{name}
	for length <= maxHops {
		theirs, output := askSSH(program, file, words...)
		if theirs == nil && strings.Contains(output, "jumphost loop") {
			return length, true
		} else if theirs == nil {
			t.Errorf("ssh %q: %s\n%s", words, output, text)
			return length, false
		}
		one := func(key string) string { return strings.Join(theirs[key], "\n") }
		if length < len(chain) {
			h := r.resolve(chain[length])
			ours := []string{h.address, h.user, h.port, strings.Join(h.keys, "\n"), h.values["hostkeyalias"]}
			if len(h.keys) == 0 {
				ours[3] = one("identityfile") // the usual ones
			}
			if want := []string{one("hostname"), one("user"), one("port"), one("identityfile"), one("hostkeyalias")}; !slices.Equal(ours, want) {
				t.Errorf("server %d on the way to %s is %q, want %q as ssh\n%s", length, name, ours, want, text)
				return length, false
			}
		}
		length++
		// ssh fills them in before it starts itself.
		fill := strings.NewReplacer("%%", "%", "%h", one("hostname"), "%n", words[len(words)-1], "%p", one("port"), "%r", one("user")).Replace
		jump, command := fill(one("proxyjump")), strings.Fields(fill(one("proxycommand")))
		switch {
		case set(jump):
			before, last := "", jump
			if i := strings.LastIndexByte(jump, ','); i >= 0 {
				before, last = jump[:i], jump[i+1:]
			}
			user, address, hasUser := strings.Cut(last, "@")
			if !hasUser {
				user, address = "", last
			}
			host, port, hasPort := strings.Cut(address, ":")
			words = nil
			if hasUser {
				words = append(words, "-l", user)
			}
			if hasPort {
				words = append(words, "-p", port)
			}
			if before != "" {
				words = append(words, "-J", before)
			}
			words = append(words, host)
		case len(command) > 1 && command[0] == "ssh":
			words = command[1:]
			words[0] = strings.Replace(words[0], "-q", "-T", 1) // or it does not say why it ends
		default:
			return length, false
		}
	}
	return length, true
}

// randomWays has blocks for the servers a, b, c and gate, which lead to each other.
func randomWays(r *rand.Rand, key string) string {
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	var b strings.Builder
	for range 2 + r.IntN(4) {
		b.WriteString(pick("Host a", "Host b", "Host c", "Host gate", "Host a b", "Host *", "Host * !gate", "Match user u1", "Match host gate.example") + "\n")
		for range 1 + r.IntN(3) {
			switch r.IntN(9) {
			case 0, 1, 2:
				b.WriteString("ProxyJump " + pick("gate", "gate", "b", "c", "none", "u1@gate", "gate:2222", "%r@gate", "u2@b:22,gate", "b,c", "none,c", "b,c,gate", "x%n", "ssh://u3@c:7/", "gate.example"))
			case 3:
				b.WriteString("ProxyCommand " + pick("ssh -W %h:%p gate", "ssh -qTxa -l u4 -W [%h]:%p gate", "ssh -p 2222 -i "+key+" -J b -W %h:%p u5@gate", "ssh -q u1@gate nc -w 5 %h %p", "connect %h %p"))
			case 4:
				b.WriteString("HostName " + pick("%h.example", "gate.example", "b.example"))
			case 5, 6:
				b.WriteString("User " + pick("u1", "u2"))
			case 7:
				b.WriteString("Port " + pick("22", "2222"))
			case 8:
				b.WriteString(pick("IdentityFile "+key, "IdentityFile /k2", "HostKeyAlias alias"))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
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
	h := r.resolve(hop{name: name})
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
func askSSH(program, file string, words ...string) (map[string][]string, string) {
	out, err := exec.Command(program, append([]string{"-T", "-F", file, "-G"}, words...)...).CombinedOutput()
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
