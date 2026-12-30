package sshconfig

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

// show writes a connection as "key: user@host:port, options, through key", with the reason if it is blocked.
func show(c found.Connection) string {
	s := fmt.Sprintf("%s %s: %s@%s:%s", c.Type, c.Key, c.Options["user"], c.Options["host"], c.Options["port"])
	for _, name := range []string{"socks_proxy", "http_proxy"} {
		if c.Options[name] != "" {
			s += " " + name + "=" + c.Options[name]
		}
	}
	if keys := filepath.ToSlash(strings.Join(c.KeyFiles, " ")); keys != home+"/.ssh/id_rsa" {
		s += " key " + keys
	}
	if c.Through != "" {
		s += " through " + c.Through
	}
	for _, n := range c.Notes {
		if n.Blocks {
			s += " BLOCKED"
		} else {
			s += " " + n.Code + " " + n.Field
		}
	}
	return s
}

func TestWays(t *testing.T) {
	const gate = "Host gate\nHostName gate.example\nUser admin\nPort 2222\n"
	const blocked = "sftp nas: me@nas: BLOCKED"
	// ssh compares the name as it stands there, and has the same user for both in the end.
	const sameUser = "Host gate\nUser %u\nMatch originalhost gate user me\n"
	for _, tt := range []struct {
		name, text string
		want       []string // beside the entry for gate, if the text begins with it
	}{
		{"another server of the file", gate + "Host nas\nProxyJump gate\n", []string{"sftp nas: me@nas: through gate"}},
		{"with a comment", "Host nas\nProxyJump a # b\nHost web\nProxyJump a#b,c\n", []string{"ssh a: me@a:", "sftp nas: me@nas: through a", "sftp web: me@web: through a"}},
		{"in the other order", "Host nas\nProxyJump gate\n" + gate, []string{"sftp nas: me@nas: through gate", "sftp gate: admin@gate.example:2222"}},
		{"one that has no block", "Host nas\nProxyJump you@gate.example:2222\n", []string{"ssh you@gate.example:2222: you@gate.example:2222", "sftp nas: me@nas: through you@gate.example:2222"}},
		{"two servers behind one", "Host nas\nProxyJump a\nHost web\nProxyJump a\n", []string{"ssh a: me@a:", "sftp nas: me@nas: through a", "sftp web: me@web: through a"}},
		{"what the line says wins", gate + "Host nas\nProxyJump you@gate\n", []string{"ssh you@gate: you@gate.example:2222", "sftp nas: me@nas: through you@gate"}},
		{"another port than in its block", gate + "Host nas\nProxyJump gate:23\n", []string{"ssh gate:23: admin@gate.example:23", "sftp nas: me@nas: through gate:23"}},
		{"what the line says is the same", gate + "Host nas\nProxyJump admin@gate:2222\n", []string{"sftp nas: me@nas: through gate"}},
		{"the usual port", "Host gate\nHost nas\nProxyJump gate:22\n", []string{"sftp gate: me@gate:", "sftp nas: me@nas: through gate"}},
		{"in two ways that are the same", "Host nas\nProxyJump a\nHost web\nProxyJump me@a\n", []string{"ssh a: me@a:", "sftp nas: me@nas: through a", "sftp web: me@web: through a"}},
		{"another address for the same user", "Host nas\nProxyJump me@gate\n" + sameUser + "HostName second.example\n", []string{"ssh me@gate: me@second.example:", "sftp nas: me@nas: through me@gate", "sftp gate: me@gate:"}},
		{"another proxy for the same user", "Host nas\nProxyJump me@gate\n" + sameUser + "ProxyCommand nc -x p:1 %h %p\n", []string{"ssh me@gate: me@gate: socks_proxy=p:1", "sftp nas: me@nas: through me@gate", "sftp gate: me@gate:"}},
		{"no program for the same user", "Host nas\nProxyJump me@gate\n" + sameUser + "ProxyCommand none\nHost gate\nProxyCommand x\n", []string{"ssh me@gate: me@gate:", "sftp nas: me@nas: through me@gate", "sftp gate: me@gate: BLOCKED"}},
		{"nothing that matters for the same user", "Host nas\nProxyJump me@gate\n" + sameUser + "LogLevel DEBUG\n", []string{"sftp nas: me@nas: through gate", "sftp gate: me@gate:"}},
		{"a chain", gate + "Host nas\nProxyJump gate,b\n", []string{"ssh b via gate: me@b: through gate", "sftp nas: me@nas: through b via gate"}},
		{"a chain in the blocks", gate + "Host b\nProxyJump gate\nHost nas\nProxyJump b\n", []string{"sftp b: me@b: through gate", "sftp nas: me@nas: through b"}},
		{"a chain that is the one in the blocks", gate + "Host b\nProxyJump gate\nHost nas\nProxyJump gate,b\n", []string{"sftp b: me@b: through gate", "sftp nas: me@nas: through b"}},
		{"the way of the last one does not count", gate + "Host b\nProxyJump c\nHost nas\nProxyJump gate,b\n",
			[]string{"ssh c: me@c:", "sftp b: me@b: through c", "ssh b via gate: me@b: through gate", "sftp nas: me@nas: through b via gate"}},
		{"the way of the first one does", "Host a\nProxyJump c\nHost nas\nProxyJump a,b\n",
			[]string{"ssh c: me@c:", "sftp a: me@a: through c", "ssh b via a: me@b: through a", "sftp nas: me@nas: through b via a"}},
		{"a full name behind another server", "CanonicalizeHostname yes\nCanonicalDomains example\nHost nas\nProxyJump a\n",
			[]string{"ssh a: me@a: not_decided host", "sftp nas: me@nas: through a"}},
		{"a full name in any case", "CanonicalizeHostname always\nCanonicalDomains example\nHost nas\nProxyJump a\n",
			[]string{"ssh a: me@a: not_decided host", "sftp nas: me@nas: through a not_decided host"}},
		{"three", "Host nas\nProxyJump a,b,c\n", []string{"ssh a: me@a:", "ssh b via a: me@b: through a", "ssh c via b via a: me@c: through b via a", "sftp nas: me@nas: through c via b via a"}},
		{"with the values of the target", "Host nas\nHostName %h.example\nUser you\nPort 5\nProxyJump %r@gate-%n-%p,%h\n",
			[]string{"ssh you@gate-nas-5: you@gate-nas-5:", "ssh nas.example via you@gate-nas-5: me@nas.example: through you@gate-nas-5", "sftp nas: you@nas.example:5 through nas.example via you@gate-nas-5"}},
		{"an address with colons", "Host nas\nProxyJump [2001:db8::1]:5\n", []string{"ssh [2001:db8::1]:5: me@2001:db8::1:5", "sftp nas: me@nas: through [2001:db8::1]:5"}},
		{"in quotes, which ssh takes for a part of the name", "Host nas\nProxyJump \"gate\"\n", []string{`ssh "gate": me@"gate":`, `sftp nas: me@nas: through "gate"`}},
		{"a server for all but itself", "Host gate\nProxyJump none\nHost *\nProxyJump gate\nHost nas\n", []string{"sftp gate: me@gate:", "sftp nas: me@nas: through gate"}},

		{"a server for all with itself", "Host gate\nHostName gate.example\nHost *\nProxyJump gate\nHost nas\n", []string{"sftp gate: me@gate.example: BLOCKED", blocked}},
		{"each through the other", "Host nas\nProxyJump b\nHost b\nProxyJump nas\n", []string{blocked, "sftp b: me@b: BLOCKED"}},
		{"without the way of the last one", "Host b\nProxyJump a\nHost nas\nProxyJump none,b\n", []string{"ssh a: me@a:", "sftp b: me@b: through a", "ssh b (2): me@b:", "sftp nas: me@nas: through b (2)"}},
		{"with its proxy all the same", "Host b\nProxyCommand nc -x p:1 %h %p\nHost nas\nProxyJump none,b\n", []string{"sftp b: me@b: socks_proxy=p:1", "sftp nas: me@nas: through b"}},
		{"through its own address", "Host nas\nHostName gate\nProxyJump gate\n", []string{"sftp nas: me@gate: BLOCKED"}},
		{"through its own address on another port", "Host nas\nHostName gate\nPort 5\nProxyJump gate\n", []string{"ssh gate: me@gate:", "sftp nas: me@gate:5 through gate"}},
		{"names that become longer and longer", "Host *\nProxyJump x%h\nHost nas\n", []string{blocked}},
		{"eleven servers", "Host nas\nProxyJump " + strings.Repeat("a,", maxHops) + "b\n", []string{blocked}},
		{"a line that ssh refuses", "Host nas\nProxyJump gate:0\n", []string{blocked}},
		{"nothing", "Host nas\nProxyJump\n", []string{blocked}},
		{"a quote that does not end", "Host nas\nProxyJump 'gate\n", []string{blocked}},
		{"nothing for a program", "Host nas\nProxyCommand # x\n", []string{blocked}},
		{"a token that ssh does not know", "Host nas\nProxyJump %u@gate\n", []string{blocked}},
		{"a variable", "Host nas\nProxyJump ${GATE}\n", []string{blocked}},
		{"an option", "Host nas\nProxyJump -oProxyCommand=x\n", []string{blocked}},
		{"a space", "Host nas\nProxyJump a b\n", []string{blocked}},

		{"with -W", gate + "Host nas\nProxyCommand ssh -W %h:%p gate\n", []string{"sftp nas: me@nas: through gate"}},
		{"with an address with colons", gate + "Host nas\nHostName 2001:db8::5\nProxyCommand ssh -W '[%h]:%p' gate\n", []string{"sftp nas: me@2001:db8::5: through gate"}},
		{"with -W and more", gate + "Host nas\nProxyCommand /usr/bin/ssh -qTxa -W[%h]:%p -p 2222 -l admin \"gate\" 2>/dev/null\n", []string{"sftp nas: me@nas: through gate"}},
		{"with a server before -W", "Host nas\nProxyCommand ssh you@gate -W %h:%p\n", []string{"ssh you@gate: you@gate:", "sftp nas: me@nas: through you@gate"}},
		{"with the port in numbers", gate + "Host nas\nProxyCommand ssh -W %h:22 gate\n", []string{"sftp nas: me@nas: through gate"}},
		{"with a key", gate + "Host nas\nProxyCommand ssh -i ~/.ssh/k -W %h:%p gate\nHost web\nProxyCommand ssh -i /gone -W %h:%p gate\n",
			[]string{"ssh gate (2): admin@gate.example:2222 key " + home + "/.ssh/k", "sftp nas: me@nas: through gate (2)", "sftp web: me@web: through gate"}},
		{"with -J", gate + "Host nas\nProxyCommand ssh -J gate -W %h:%p b\n", []string{"ssh b via gate: me@b: through gate", "sftp nas: me@nas: through b via gate"}},
		{"a program of Windows", gate + "Host nas\nProxyCommand C:\\Windows\\System32\\OpenSSH\\ssh.exe -W %h:%p gate\n", []string{"sftp nas: me@nas: through gate"}},
		{"with nc", gate + "Host nas\nProxyCommand ssh -q gate nc -w 5 %h %p\n", []string{"sftp nas: me@nas: through gate jump ProxyCommand"}},
		{"with nc in quotes", gate + "Host nas\nProxyCommand ssh gate '/bin/netcat %h %p'\n", []string{"sftp nas: me@nas: through gate jump ProxyCommand"}},

		{"with nc on a server behind a program", "Host nas\nProxyCommand ssh gate nc %h %p\nHost gate\nProxyCommand x\n", []string{blocked, "sftp gate: me@gate: BLOCKED"}},
		{"with a name in which a shell sees a quote", gate + "Host nas\nUser \"o'neil\"\nProxyCommand ssh -W %h:%p gate -l %r\n", []string{"sftp nas: o'neil@nas: BLOCKED"}},

		{"SOCKS", "Host nas\nProxyCommand nc -X 5 -x proxy.example:9050 %h %p\n", []string{"sftp nas: me@nas: socks_proxy=proxy.example:9050"}},
		{"SOCKS without a number and a port", "Host nas\nProxyCommand nc -x 127.0.0.1 %h %p\n", []string{"sftp nas: me@nas: socks_proxy=127.0.0.1:1080"}},
		{"HTTP", "Host nas\nProxyCommand /usr/bin/nc -X connect -x proxy.example:8080 %h %p\n", []string{"sftp nas: me@nas: http_proxy=http://proxy.example:8080"}},
		{"HTTP without a port", "Host nas\nProxyCommand nc -X connect -x proxy.example %h %p\n", []string{"sftp nas: me@nas: http_proxy=http://proxy.example:3128"}},
		{"a proxy before the next server", "Host gate\nProxyCommand nc -x p:1 %h %p\nHost nas\nProxyJump gate\n", []string{"sftp gate: me@gate: socks_proxy=p:1", "sftp nas: me@nas: through gate"}},
		{"nc that goes there directly", "Host nas\nProxyCommand nc %h %p\n", []string{"sftp nas: me@nas:"}},
	} {
		all, _, err := Read([]byte(tt.text), here(home+"/.ssh/id_rsa", home+"/.ssh/k"))
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		var got []string
		for _, c := range all {
			got = append(got, show(c))
		}
		if strings.HasPrefix(tt.text, gate) {
			if got[0] != "sftp gate: admin@gate.example:2222" {
				t.Errorf("%s: gate is %q", tt.name, got[0])
			}
			got = got[1:]
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}
}

// One word that nobody knows, and it is a program as any other. The same holds for every server behind it.
func TestProgramsAreNotStarted(t *testing.T) {
	for _, command := range []string{
		"cloudflared access ssh --hostname %h", "sh -c 'ssh -W %h:%p gate'", "ssh -W %h:%p gate; true", "ssh -W %h:%p gate | tee /tmp/x", "ssh -W %h:%p $GATE", "ssh -W %h:%p `gate`",
		"ssh -W %h:%p gate &", "ssh -W %h:%p gate 2>/tmp/x", `ssh -W %h:%p ga\te`, "ssh -W %h:%p \"$(gate)\"", "ssh -W %h:%p 'gate", "ssh -W %h:%p gate # note",
		"ssh -F other -W %h:%p gate", "ssh -o ProxyCommand=x -W %h:%p gate", "ssh -4 -W %h:%p gate", "ssh -W %h:%p -W a:1 gate", "ssh -W %h:%p -i k gate", "ssh -W %h:%p -i ~you/k -i /k gate",
		"ssh -W %h:%p -p 0 gate", "ssh -W %h:%p -", "ssh -W %h:%p", "ssh -W %h:%p gate -l", "ssh -W", "ssh", "ssh gate", "ssh -W %h:%p gate true", "ssh -W other:%p gate", "ssh -W %h:23 gate", "ssh -W %h gate",
		"ssh -W %h:%u gate", "ssh -W %h:%p ssh://gate/x", "ssh -W %h:%p u@", "ssh -W %h:%p a/b", "ssh -W %h:%p 'a b'", "ssh -W %h:%p -J a -J b gate",
		"ssh gate nc -x proxy:1 %h %p", "ssh gate nc other %p", "ssh gate nc %h", "ssh gate sudo nc %h %p", "ssh gate nc %h %p extra", "ssh gate 'nc %h %p; true'",
		"nc -X 4 -x proxy:1 %h %p", "nc -x ssh://proxy:1 %h %p", "nc -x proxy:0 %h %p", "nc -x u@proxy:1 %h %p", "nc -P me -x proxy:1 %h %p", "ncat -x proxy:1 %h %p", "nc -x proxy:1 other %p", "/opt/nc2 %h %p", "nc -F %h %p", "-",
	} {
		all, _, err := Read([]byte("Host gate\nHost nas\nProxyCommand "+command+"\nHost web\nProxyJump nas\n"), here())
		if err != nil || len(all) != 3 {
			t.Errorf("%s: %+v, %v", command, all, err)
			continue
		}
		for i, about := range []string{"ssh reaches this server through a program (", "ssh reaches “nas”, which is on the way to this server, through a program ("} {
			n := all[i+1].Notes[len(all[i+1].Notes)-1]
			if !n.Blocks || n.Code != found.Jump || n.Field != "ProxyCommand" || !strings.HasPrefix(n.Message, about) || all[i+1].Through != "" {
				t.Errorf("%s: %+v", command, all[i+1])
			}
		}
	}
	// With this, the program hands over a connection of its own.
	all, _, err := Read([]byte("Host nas\nProxyCommand ssh -W %h:%p gate\nProxyUseFdpass yes\n"), here())
	if err != nil || len(all) != 1 || !strings.Contains(show(all[0]), "BLOCKED") {
		t.Errorf("ProxyUseFdpass: %+v, %v", all, err)
	}
}

// The way there is the only thing that no note may hide.
func TestTextsAboutWays(t *testing.T) {
	for text, want := range map[string]string{
		"ProxyJump gate:0":                "filebridge cannot read how ssh reaches this server (ProxyJump).",
		"ProxyJump nas":                   "The way to this server leads in a circle, so ssh does not reach it either.",
		"ProxyJump a,b,c,d,e,f,g,h,i,j,k": "There are more than 10 servers on the way to this one, which is more than filebridge follows.",
		"ProxyCommand ssh gate nc %h %p":  "ssh starts a program on “gate” that connects to this server. filebridge asks “gate” itself for the connection, which its owner has to allow (AllowTcpForwarding).",
	} {
		all, _, err := Read([]byte("Host nas\n"+text+"\n"), here(home+"/.ssh/id_rsa"))
		if err != nil {
			t.Fatal(err)
		}
		if n := all[len(all)-1].Notes; len(n) != 1 || n[0].Message != want {
			t.Errorf("%s: %+v, want %q", text, n, want)
		}
	}
}

func TestLongWay(t *testing.T) {
	var b strings.Builder
	for i := range maxHops + 1 {
		fmt.Fprintf(&b, "Host s%d\nProxyJump s%d\n", i, i+1)
	}
	all, _, err := Read([]byte(b.String()), here(home+"/.ssh/id_rsa"))
	if err != nil || len(all) != maxHops+2 {
		t.Fatalf("got %+v, %v", all, err)
	}
	for _, c := range all {
		if blocked := strings.Contains(show(c), "BLOCKED"); blocked != (c.Key == "s0") {
			t.Errorf("%s", show(c))
		}
	}
}

// Each name of the file can name others that are not in it.
func TestManyServersOnWays(t *testing.T) {
	var b strings.Builder
	for i := range maxOnWays + 5 {
		fmt.Fprintf(&b, "Host s%d\nProxyJump g%d\n", i, i)
	}
	all, _, err := Read([]byte(b.String()), here(home+"/.ssh/id_rsa"))
	if err != nil || len(all) != 2*maxOnWays+5 {
		t.Fatalf("%d connections, %v", len(all), err)
	}
	for i, c := range all {
		if blocked := strings.Contains(show(c), "BLOCKED"); blocked != (i >= 2*maxOnWays) {
			t.Errorf("%d: %s", i, show(c))
		}
	}
}
