package address

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// told is a place as one line: the types, the options in their order, the root and the path, and then what was left out and the notes.
func told(p Place) string {
	words := []string{strings.Join(p.Types, "|")}
	if p.Connection != "" {
		words = []string{"<" + p.Connection + ">"}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Options)) {
		words = append(words, name+"="+p.Options[name])
	}
	where := p.Root + " : " + p.Path
	if p.FromHome {
		where = "~" + where
	}
	words = append(words, "["+where+"]")
	for _, name := range p.LeftOut {
		words = append(words, "-"+name)
	}
	for _, n := range p.Notes {
		words = append(words, "!"+n.Code)
	}
	return strings.Join(words, " ")
}

func TestRead(t *testing.T) {
	const wrong = "wrong"
	for _, test := range [][2]string{
		// SSH.
		{"sftp://anna@nas.example/srv/x", "sftp host=nas.example user=anna [/ : srv/x]"},
		{"ssh://anna@nas.example/srv/x", "sftp host=nas.example user=anna [/ : srv/x]"},
		{"  SFTP://anna@NAS.Example./srv/x/ ", "sftp host=nas.example user=anna [/ : srv/x]"},
		{"sftp://nas.example", "sftp host=nas.example [~ : ]"},
		{"sftp://nas.example/", "sftp host=nas.example [/ : ]"},
		{"sftp://anna@nas.example/~", "sftp host=nas.example user=anna [~ : ]"},
		{"sftp://anna@nas.example/~/x", "sftp host=nas.example user=anna [~ : x]"},
		{"sftp://anna@nas.example/~/x//y/./", "sftp host=nas.example user=anna [~ : x/y]"},
		{"sftp://anna@nas.example/~anna/x", "sftp host=nas.example user=anna [/ : ~anna/x]"},
		{"sftp://anna@nas.example/%7E/x", "sftp host=nas.example user=anna [/ : ~/x]"},
		{"sftp://nas.example:22/x", "sftp host=nas.example [/ : x]"},
		{"sftp://nas.example:2222/x", "sftp host=nas.example port=2222 [/ : x]"},
		{"sftp://nas.example:02222/x", "sftp host=nas.example port=2222 [/ : x]"},
		{"sftp://nas.example/100% done", "sftp host=nas.example [/ : 100% done]"},
		{"sftp://nas.example/100%25 done/%41%2fb", "sftp host=nas.example [/ : 100% done/A/b]"},
		{"sftp://nas.example/a?b#c", "sftp host=nas.example [/ : a?b#c]"},
		{"sftp://nas.example/İstanbul/ç%C3%BC", "sftp host=nas.example [/ : İstanbul/çü]"},
		{"sftp://nas.example/mail/a@b", "sftp host=nas.example [/ : mail/a@b]"},
		{"sftp://nas.example:22/mail/a%40b", "sftp host=nas.example [/ : mail/a@b]"},
		{"sftp://anna%40corp.example@nas.example/x", "sftp host=nas.example user=anna@corp.example [/ : x]"},
		{"sftp://anna@corp.example@nas.example/x", "sftp host=nas.example user=anna@corp.example [/ : x]"},
		{"sftp://anna:hunter2@nas.example/x", "sftp host=nas.example user=anna [/ : x] -password"},
		{"sftp://anna:hun:ter@2@nas.example/x", "sftp host=nas.example user=anna [/ : x] -password"},
		{"sftp://anna:@nas.example/x", "sftp host=nas.example user=anna [/ : x]"},
		{"sftp://[2001:DB8::1]:2222/x", "sftp host=[2001:db8::1] port=2222 [/ : x]"},
		{"sftp://[fe80::1%25eth0]/x", "sftp host=[fe80::1%eth0] [/ : x]"},
		{"sftp://[fe80::1%2500]/x", "sftp host=[fe80::1%00] [/ : x]"},
		{"sftp://192.0.2.7/x", "sftp host=192.0.2.7 [/ : x]"},
		{"sftp://my_nas/x", "sftp host=my_nas [/ : x]"},
		{"sftp://münchen.example/x", "sftp host=xn--mnchen-3ya.example [/ : x] !other_letters"},
		{"sftp://n\u0430s.example/x", "sftp host=xn--ns-7kc.example [/ : x] !other_letters"},
		{"sftp://xn--mnchen-3ya.example/x", "sftp host=xn--mnchen-3ya.example [/ : x] !other_letters"},
		{"sftp://nas.example/x/%2e", "sftp host=nas.example [/ : x]"}, {"sftp://nas.example/x%2F", "sftp host=nas.example [/ : x]"}, // so whoever deletes it has to look first
		{"sftp://nas.example/x/../y", wrong}, {"sftp://nas.example/x/%2E%2e/y", wrong}, {"sftp://nas.example/%00", wrong},
		{"sftp://nas.example/%FF", wrong}, {"sftp://2001:db8::1/x", wrong}, {"sftp://[2001:db8::1/x", wrong}, {"sftp://[nas]/x", wrong}, {"sftp://[fe80::1%25%0A]/x", wrong},
		{"sftp://nas.example:0/x", wrong}, {"sftp://nas.example:99999/x", wrong}, {"sftp://nas.example:ssh/x", wrong}, {"sftp:///x", wrong},
		{"sftp://", wrong}, {"sftp://nas example/x", wrong}, {"sftp://nas.example?x", wrong}, {"sftp://-nas.example/x", wrong}, {"sftp://nas..example/x", wrong},
		{"sftp://an%0Ana@nas.example/x", wrong}, {"sftp://nas.example/a\nb", wrong},
		// SSH, without a scheme.
		{"anna@nas.example:x", "sftp host=nas.example user=anna [~ : x]"},
		{"anna@nas.example:100%41 x/", "sftp host=nas.example user=anna [~ : 100%41 x]"},
		{"anna@nas.example:~/x", "sftp host=nas.example user=anna [~ : x]"},
		{"anna@nas.example:/srv/x", "sftp host=nas.example user=anna [/ : srv/x]"},
		{"anna@nas.example", "sftp host=nas.example user=anna [~ : ]"},
		{"anna@nas.example:", "sftp host=nas.example user=anna [~ : ]"},
		{"anna@nas.example:2222", "sftp host=nas.example port=2222 user=anna [~ : ] !two_ways"},
		{"anna:hunter2@nas.example", "sftp host=nas.example user=anna [~ : ] -password"},
		{"anna:hunter2@nas.example:x", "sftp host=nas.example user=anna [~ : x] -password"},
		{"nas.example", "sftp host=nas.example [~ : ]"},
		{"nas.example:2222", "sftp host=nas.example port=2222 [~ : ]"},
		{"nas.example:22", "sftp host=nas.example [~ : ]"},
		{"[2001:db8::1]", "sftp host=[2001:db8::1] [~ : ]"},
		{"[2001:db8::1]:2222", "sftp host=[2001:db8::1] port=2222 [~ : ]"},
		{"anna@[2001:db8::1]:x", "sftp host=[2001:db8::1] user=anna [~ : x]"},
		{"anna:hun@ter2@nas.example:x", "sftp host=nas.example user=anna [~ : x] -password"},
		{"anna:hunter2@nas.example:x@y", wrong}, {"mailto:anna@nas.example", wrong}, {"MailTo:anna", wrong},
		{"nas.example/x", wrong}, {"my server", wrong}, {"anna@nas.example:x@y", wrong}, {"anna:a/b@nas.example", wrong}, {"2001:db8::1", "<2001> [ : db8::1]"},
		// FTP.
		{"ftp://anna@nas.example/x", "ftp explicit_tls=true host=nas.example user=anna [/ : x] !encrypted_now"},
		{"ftp://nas.example:2121/~/x", "ftp explicit_tls=true host=nas.example port=2121 [~ : x] !encrypted_now"},
		{"ftp://nas.example/%2Fsrv/x", "ftp explicit_tls=true host=nas.example [/ : srv/x] !encrypted_now"},
		{"ftp://nas.example:990/x", "ftp host=nas.example port=990 tls=true [/ : x]"},
		{"ftps://nas.example/x", "ftp host=nas.example port=990 tls=true [/ : x] !two_ways"},
		{"ftps://nas.example:990/x", "ftp host=nas.example port=990 tls=true [/ : x]"},
		{"ftps://nas.example:21/x", "ftp explicit_tls=true host=nas.example [/ : x]"},
		{"ftps://nas.example:2121/x", "ftp explicit_tls=true host=nas.example port=2121 [/ : x]"},
		{"ftpes://nas.example/x", "ftp explicit_tls=true host=nas.example [/ : x]"},
		// The web.
		{"https://cloud.example/dav/files/anna/", "webdav|http url=https://cloud.example/dav/files/anna [ : ]"},
		{"https://cloud.example", "webdav|http url=https://cloud.example [ : ]"},
		{"https://cloud.example:443/a%20b/100%/ü", "webdav|http url=https://cloud.example/a%20b/100%25/%C3%BC [ : ]"},
		{"https://cloud.example:8443/a?x=1#y", "webdav|http url=https://cloud.example:8443/a [ : ] !rest_left_out"},
		{"https://cloud.example?x=1", "webdav|http url=https://cloud.example [ : ] !rest_left_out"},
		{"https://anna:hunter2@cloud.example/a", "webdav url=https://cloud.example/a user=anna [ : ] -password"},
		{"davs://anna@cloud.example/a?b#c", "webdav url=https://cloud.example/a%3Fb%23c user=anna [ : ]"},
		{"webdavs://cloud.example/a", "webdav url=https://cloud.example/a [ : ]"},
		{"dav://localhost:8080/a", "webdav url=http://localhost:8080/a [ : ]"},
		{"http://localhost/a", "webdav|http url=http://localhost/a [ : ]"},
		{"davs://[2001:db8::1]:8443/a", "webdav url=https://[2001:db8::1]:8443/a [ : ]"},
		{"https://[fe80::1%25eth0]/a", "webdav|http url=https://[fe80::1%25eth0]/a [ : ]"},
		{"davs://cloud.example/a@b", "webdav url=https://cloud.example/a%40b [ : ]"},
		{"https://cloud.example/a/../b", wrong}, {"https://cloud.example/%00", wrong}, {"https:///a", wrong}, {"davs://cloud.example?a", wrong},
		// SMB.
		{"smb://anna@nas.example/share/x", "smb host=nas.example user=anna [ : share/x]"},
		{"smb://nas.example", "smb host=nas.example [ : ]"},
		{"smb://CORP;anna@nas.example:4455/share", "smb domain=CORP host=nas.example port=4455 user=anna [ : share]"},
		{"smb://CORP%5Canna:hunter2@nas.example/share", `smb host=nas.example user=CORP\anna [ : share] -password`},
		{"smb://nas.example/~/x", "smb host=nas.example [ : ~/x]"},
		{`\\nas.example\share\my files\100%41`, "smb host=nas.example [ : share/my files/100%41]"},
		{`\\NAS`, "smb host=nas [ : ]"},
		{`\\anna@nas.example\share`, wrong}, {`\\anna:/hunter2@nas.example`, wrong}, {`\\nas.example\share\..\x`, wrong}, {`\\`, wrong},
		// S3.
		{"s3://bucket/x", "s3 provider=AWS [bucket : x]"},
		{"s3:/bucket/x/", "s3 provider=AWS [bucket : x]"},
		{"s3://My.Bucket", "s3 provider=AWS [My.Bucket : ]"},
		{"s3://nas.example:443/bucket/x/y", "s3 endpoint=https://nas.example provider=Other [bucket : x/y]"},
		{"s3://nas.example:443", "s3 endpoint=https://nas.example provider=Other [ : ]"},
		{"s3://nas.example:9000/bucket/x", "s3 endpoint=https://nas.example:9000 provider=Other [bucket : x]"},
		{"s3://KEYID@nas.example/bucket", "s3 endpoint=https://nas.example provider=Other [bucket : ] -access_key_id"},
		{"s3://KEYID:hunter2@nas.example/bucket", "s3 endpoint=https://nas.example provider=Other [bucket : ] -access_key_id -password"},
		{"s3://bucket//x", wrong}, {"s3://bucket/x//", wrong}, {"s3://bucket//", wrong}, {"s3://bucket/%2Fx", wrong}, {"s3://nas.example:443//bucket", wrong},
		{"s3://", wrong}, {"s3://bucket/a//b", wrong}, {"s3://bucket/a/./b", wrong}, {"s3://bucket/../b", wrong}, {"s3://my bucket/x", wrong},
		// Saved connections and this computer.
		{"NAS:x/y/", "<NAS> [ : x/y]"}, {"NAS:", "<NAS> [ : ]"}, {"my server:a:b", "<my server> [ : a:b]"}, {"c_abcdefghijkl:x", "<c_abcdefghijkl> [ : x]"},
		{"file:///x/100%25", "<local> [ : x/100%]"}, {"file://localhost/x", "<local> [ : x]"}, {"/x/%41", "<local> [ : x/%41]"},
		{"~/x", "<local> [~ : x]"}, {"~", "<local> [~ : ]"}, {"/", "<local> [ : ]"},
		{"file://nas.example/x", wrong}, {"/x/../y", wrong}, {"NAS:x/../y", wrong},
		// What nobody knows.
		{"", wrong}, {" ", wrong}, {"gopher://nas.example/x", wrong}, {"sftp:/" + "/nas.example/" + strings.Repeat("x", longest), wrong}, {"sftp://nas.example/\xff", wrong},
	} {
		p, err := Read(test[0])
		if got := told(p); test[1] == wrong {
			if code := wire.CodeOf(err); code != wire.CodeOptionInvalid || !strings.Contains(fmt.Sprintf("%+v", p), "Types:[]") {
				t.Errorf("%q: got %s, %v; want an error", test[0], got, err)
			}
		} else if err != nil || got != test[1] {
			t.Errorf("%q:\n got %s, %v\nwant %s", test[0], got, err, test[1])
		}
	}
}

// A password never gets into an answer or an error, whatever is around it.
func TestNoPasswordComesBack(t *testing.T) {
	const secret = "geheim"
	begins := []string{"", "sftp://", "ftp://", "https://", "davs://", "smb://", "s3://", "file://", "gopher://", "s3:/"}
	users := []string{"anna", "", "an@na", "CORP;anna", "an/na", "an%na"}
	passwords := []string{secret, "a/" + secret, "a?" + secret, "a#" + secret, "a@" + secret, secret + "@b", secret + "/b", "a:" + secret, "%zz" + secret, "%00" + secret, secret + "\n",
		"[" + secret, secret + "]", secret + `\x`}
	hosts := []string{"nas.example", "nas.example:2222", "nas.example:x", "nas example", "", "[::1]", "[::1", "nas.example/x", "nas.example/x@y", "nas.example/..", "nas.example:/x"}
	taken := 0
	for _, begin := range begins { // a share of Windows, \\nas.example\share, has no place for a password
		for _, user := range users {
			for _, password := range passwords {
				for _, host := range hosts {
					text := begin + user + ":" + password + "@" + host
					p, err := Read(text)
					if err != nil {
						if strings.Contains(fmt.Sprintf("%+v %#v", err, err), secret) {
							t.Errorf("%q: the error is %v", text, err)
						}
						continue
					}
					if taken++; strings.Contains(fmt.Sprintf("%+v", p), secret) && !slices.Contains(p.Types, s3) || !slices.Contains(p.LeftOut, Password) {
						t.Errorf("%q: got %+v", text, p)
					}
				}
			}
		}
	}
	if taken < 500 {
		t.Errorf("only %d of the addresses can be read, so this proves little", taken)
	}
}

func TestFit(t *testing.T) {
	nas := func(more ...string) map[string]string {
		options := map[string]string{"host": "nas.example", "port": "22", "user": "anna"}
		for i := 0; i < len(more); i += 2 {
			options[more[i]] = more[i+1]
		}
		return options
	}
	const other, root = "another server", "another root"
	for _, test := range []struct {
		text, typ, root string
		options         map[string]string
		want            string // the path and the depth, or one of the two above
	}{
		{"sftp://anna@nas.example/srv/x", "sftp", "/", nas(), "srv/x 0"},
		{"sftp://nas.example/srv/x", "sftp", "/srv", nas(), "x 1"},
		{"sftp://nas.example/srv/x", "sftp", "/srv/x/", nas("port", ""), " 2"},
		{"sftp://nas.example/srv/xy", "sftp", "/srv/x", nas(), root},
		{"sftp://nas.example/srv", "sftp", "/srv/x", nas(), root},
		{"sftp://nas.example/Srv/x", "sftp", "/srv", nas(), root},
		{"sftp://nas.example/srv/x", "sftp", "", nas(), root},
		{"sftp://nas.example/~/x", "sftp", "/", nas(), root},
		{"sftp://nas.example/~/docs/x", "sftp", "docs", nas(), "x 1"},
		{"nas.example", "sftp", "", nas("host", "NAS.example."), " 0"},
		{"sftp://bob@nas.example/x", "sftp", "/", nas(), other},
		{"sftp://Anna@nas.example/x", "sftp", "/", nas(), other},
		{"sftp://nas.example:2222/x", "sftp", "/", nas(), other},
		{"sftp://nas2.example/x", "sftp", "/", nas(), other},
		{"sftp://nas.example/x", "ftp", "/", nas("port", "22"), other},
		{"sftp://[2001:db8:0::1]/x", "sftp", "/", nas("host", "2001:DB8::1"), "x 0"},
		{"sftp://münchen.example/x", "sftp", "/", nas("host", "münchen.example"), "x 0"},
		{"sftp://nas.example/x", "sftp", "/", nas("host", "not a server"), other},
		{"ftp://nas.example/x", "ftp", "/", nas("port", "21"), "x 0"},
		{"ftps://nas.example/x", "ftp", "/", nas("port", "21"), other},
		{"smb://corp;ANNA@nas.example/Photos/x", "smb", "photos", nas("port", "", "domain", "CORP"), "x 1"},
		{"smb://nas.example/photos/X/y", "smb", "photos/x", nas("port", "445"), root},
		{"smb://home;anna@nas.example/photos", "smb", "", nas("port", "", "domain", "CORP"), other},
		{"smb://Workgroup;anna@nas.example/photos", "smb", "", nas("port", ""), "photos 0"},
		{"smb://CORP;anna@nas.example/photos", "smb", "", nas("port", ""), other},
		{"https://cloud.example/dav/anna/x y", "webdav", "", map[string]string{"url": "https://Cloud.example:443/dav/anna/"}, "x y 2"},
		{"https://cloud.example/dav/anna/x/z", "webdav", "x", map[string]string{"url": "https://cloud.example/dav/anna", "user": "anna"}, "z 3"},
		{"https://cloud.example/files/x", "http", "", map[string]string{"url": "https://anna@cloud.example/files/"}, "x 1"},
		{"davs://cloud.example/files/x", "http", "", map[string]string{"url": "https://cloud.example/files/"}, other},
		{"davs://bob@cloud.example/files", "webdav", "", map[string]string{"url": "https://anna@cloud.example/files"}, other},
		{"https://cloud.example/dav/anna", "webdav", "x", map[string]string{"url": "https://cloud.example/dav/anna"}, root},
		{"https://cloud.example/dav/bob", "webdav", "", map[string]string{"url": "https://cloud.example/dav/anna"}, other},
		{"dav://localhost:8080/x", "webdav", "", map[string]string{"url": "http://localhost:8080"}, "x 0"},
		{"https://localhost:8080/base/x", "webdav", "", map[string]string{"url": "http://localhost:8080/base"}, other}, // it would go there without encryption
		{"http://localhost:8080/x", "webdav", "", map[string]string{"url": "https://localhost:8080"}, other},
		{"https://localhost:8080/x", "http", "", map[string]string{"url": "http://localhost:8080"}, other},
		{"https://cloud.example/a/b", "webdav", "", map[string]string{"url": "https://cloud.example/a%2Fb"}, other},
		{"https://cloud.example/a", "webdav", "", map[string]string{"url": "https://cloud.example/a?token=1"}, other},
		{"s3://bucket/x", "s3", "bucket", map[string]string{"provider": "AWS"}, "x 1"},
		{"s3://bucket/x", "s3", "", map[string]string{}, "bucket/x 0"},
		{"s3://bucket/x", "s3", "", map[string]string{"provider": "AWS", "region": "eu-central-1"}, "bucket/x 0"},
		{"s3://bucket/x", "s3", "bucket", map[string]string{"provider": "AWS", "region": "cn-north-1"}, other},
		{"s3://bucket/x", "s3", "", map[string]string{"provider": "AWS", "region": "us-gov-west-1"}, other},
		{"s3://bucket/x/y", "s3", "bucket//x", map[string]string{"provider": "AWS"}, root},
		{"sftp://nas.example/srv/x", "sftp", "//srv//", nas(), "x 1"},
		{"https://cloud.example/a/b", "webdav", "", map[string]string{"url": "https://cloud.example/a//b"}, other},
		{"https://cloud.example/a//b/c", "webdav", "", map[string]string{"url": "https://cloud.example/a//b"}, "c 3"},
		{"https://cloud.example//x", "webdav", "", map[string]string{"url": "https://cloud.example"}, "/x 0"}, // which no server gets
		{"https://cloud.example//x", "webdav", "", map[string]string{"url": "https://cloud.example/x"}, other},
		{"s3://bucket/x", "s3", "", map[string]string{"provider": "Wasabi"}, other},
		{"s3://bucket/x", "s3", "", map[string]string{"provider": "Minio", "endpoint": "bucket"}, other},
		{"s3://nas.example:443/bucket/x", "s3", "", map[string]string{"provider": "Minio", "endpoint": "nas.example"}, "bucket/x 0"},
		{"s3://KEYID@nas.example:9000/bucket/x", "s3", "bucket", map[string]string{"provider": "Minio", "endpoint": "http://nas.example:9000/"}, "x 1"},
	} {
		p, err := Read(test.text)
		if err != nil {
			t.Fatal(err)
		}
		f := p.Fit(test.typ, test.root, test.options)
		got := fmt.Sprint(f.Path, " ", f.Depth)
		if !f.Server {
			got = other
		} else if !f.Inside {
			got = root
		}
		if got != test.want {
			t.Errorf("%s at %s %q %v: got %q, want %q", test.text, test.typ, test.root, test.options, got, test.want)
		}
	}
}

func TestWrite(t *testing.T) {
	for _, test := range []struct {
		typ, root, start string
		options          string
		want             string // "" for none
	}{
		{"sftp", "/", "", "host=nas.example", "sftp://nas.example/"},
		{"sftp", "", "", "host=nas.example user=anna", "sftp://anna@nas.example/~"},
		{"sftp", "docs", "a@b:c%41", "host=nas.example user=an@na port=2222", "sftp://an%40na@nas.example:2222/~/docs/a%40b%3Ac%2541"},
		{"sftp", "/~", "x", "host=2001:db8::1", "sftp://[2001:db8::1]/%7E/x"},
		{"sftp", "/", "", "host=fe80::1%eth0", "sftp://[fe80::1%25eth0]/"},
		{"sftp", "/srv/", "İş?", "host=nas.example port=22", "sftp://nas.example/srv/%C4%B0%C5%9F%3F"},
		{"sftp", "", "", "host=nas.example jump=c_abcdefghijkl", ""},
		{"sftp", "", "", "host=nas.example socks_proxy=proxy.example:1080", ""},
		{"sftp", "/a/../b", "", "host=nas.example", ""},
		{"sftp", "", "", "", ""},
		{"ssh", "", "", "host=nas.example", ""},
		{"ftp", "/", "x", "host=nas.example explicit_tls=1", "ftpes://nas.example/x"},
		{"ftp", "", "x", "host=nas.example port=990 tls=true", "ftps://nas.example:990/~/x"},
		{"ftp", "", "x", "host=nas.example tls=true", ""},
		{"ftp", "", "x", "host=nas.example port=990 explicit_tls=true", ""},
		{"ftp", "", "x", "host=localhost", ""},
		{"smb", "share", "x", "host=nas.example domain=WORKGROUP user=anna", "smb://anna@nas.example/share/x"},
		{"smb", "", "", "host=nas.example domain=CORP user=anna", "smb://CORP;anna@nas.example/"},
		{"smb", "", "", "host=nas.example domain=CORP", "smb://CORP;@nas.example/"},
		{"webdav", "x", "y z", "url=https://cloud.example/dav/a%20b/ user=anna", "davs://anna@cloud.example/dav/a%20b/x/y%20z"},
		{"webdav", "", "", "url=http://localhost:8080", "dav://localhost:8080/"},
		{"webdav", "", "", "url=https://cloud.example/?a=b", ""},
		{"http", "", "x", "url=https://files.example/pub", "https://files.example/pub/x"},
		{"s3", "bucket", "x", "provider=AWS region=eu-central-1", "s3://bucket/x"},
		{"s3", "", "", "provider=AWS", ""},
		{"s3", "bucket", "", "provider=AWS region=cn-north-1", ""},
		{"s3", "bucket", "", "provider=Wasabi region=eu-central-1", ""},
		{"s3", "bucket/a//b", "", "provider=AWS", ""},
		{"s3", "bucket", "x", "provider=Minio endpoint=https://nas.example", "s3://nas.example:443/bucket/x"},
		{"s3", "", "", "provider=Minio endpoint=nas.example:9000", "s3://nas.example:9000/"},
		{"s3", "", "", "provider=Minio endpoint=http://localhost:9000", ""},
		{"dropbox", "", "x", "client_id=x", ""},
	} {
		options := map[string]string{}
		for _, option := range strings.Fields(test.options) {
			name, value, _ := strings.Cut(option, "=")
			options[name] = value
		}
		got, ok := Write(test.typ, test.root, test.start, options)
		if ok != (test.want != "") || ok && got != test.want {
			t.Errorf("%s %q %q %s: got %q, %t, want %q", test.typ, test.root, test.start, test.options, got, ok, test.want)
		}
	}
}

// Reading what was written leads to the same server, the same user and the same folder.
func TestWriteAndRead(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	one := func(all ...string) string { return all[random.IntN(len(all))] }
	folder := func(most int) string {
		all := make([]string, random.IntN(most+1))
		for i := range all {
			for range 1 + random.IntN(4) {
				all[i] += one("a", "~", "%", "%41", " ", "@", ":", ";", "?", "#", "&", "+", `"`, "ı", "ş", "é", "日", "[", "..x", "…", "'", "$")
			}
		}
		return strings.Join(all, "/")
	}
	written := map[string]int{}
	for range 5_000 {
		typ := one(sftp, ftp, smb, webdav, web, s3)
		root, start := folder(3), folder(3)
		if hasHome(typ) && random.IntN(2) == 0 {
			root = "/" + root
		}
		host, port := one("nas.example", "10.0.0.7", "2001:db8::1", "fe80::1%00", "xn--mnchen-3ya.example", "NAS"), one("", "22", "21", "443", "990", "8443")
		options := map[string]string{"host": host, "port": port, "user": one("", "anna", "an@na", "a:b", "a;b", `CORP\anna`, "İpek", "%41")}
		at := host
		if strings.Contains(host, ":") {
			at = "[" + strings.Replace(host, "%", "%25", 1) + "]"
		}
		if port != "" {
			at += ":" + port
		}
		switch typ {
		case ftp:
			options[one("tls", "explicit_tls")] = "true"
		case smb:
			options["domain"] = one("", "WORKGROUP", "CORP", "my;corp")
		case webdav, web:
			options = map[string]string{"url": one("https://", "http://") + at + one("", "/", "/dav/a%20b", "/ü/"), "user": options["user"]}
		case s3:
			options = map[string]string{"provider": "AWS", "region": one("", "eu-central-1", "us-gov-west-1")}
			if random.IntN(2) == 0 {
				options = map[string]string{"provider": "Minio", "endpoint": one("https://", "") + at}
			}
		}
		text, ok := Write(typ, root, start, options)
		if !ok {
			continue
		}
		p, err := Read(text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if slices.ContainsFunc(p.Notes, func(n wire.ImportNote) bool { return n.Code != OtherLetters }) || len(p.LeftOut) > 0 {
			t.Errorf("%s: got %s", text, told(p))
		}
		// The new connection that people would get from this address.
		again, ok := Write(p.Types[0], p.Root, p.Path, p.Options)
		if typ == web {
			again = strings.Replace(again, "dav", "http", 1)
		}
		if !ok || again != text {
			t.Errorf("%s %q %q %v: got %s, and then %q", typ, root, start, options, text, again)
		}
		want, _ := serverOf(typ, options)
		got, _ := serverOf(typ, p.Options)
		if want.host != got.host || want.port != got.port || want.user != got.user || cmp.Or(want.domain, usualDomain) != cmp.Or(got.domain, usualDomain) {
			t.Errorf("%s: got %+v, want %+v", text, got, want)
		}
		if home := hasHome(typ) && !strings.HasPrefix(root, "/"); p.FromHome != home ||
			!slices.Equal(slices.Concat(got.base, names(typ, p.Root), names(typ, p.Path)), slices.Concat(want.base, names(typ, root), names(typ, start))) {
			t.Errorf("%s: got %s, want %q and %q", text, told(p), root, start)
		}
		written[typ]++
	}
	for _, typ := range []string{sftp, ftp, smb, webdav, web, s3} {
		if written[typ] < 100 {
			t.Errorf("only %d addresses of %s, so this proves little", written[typ], typ)
		}
	}
}

// One letter is a drive of Windows and no scheme. Otherwise nobody could write C://Users, and %41 in a name would be a code.
func TestDriveIsNoScheme(t *testing.T) {
	for text, want := range map[string]bool{"C://Users": false, "c://a%41/": false, "s3://bucket": true, "sftp://nas.example": true} {
		if HasScheme(text) != want {
			t.Errorf("%q has a scheme: %v, want %v", text, !want, want)
		}
	}
}

// Other programs have the port in a field of its own. Whoever has written it behind the name would get a connection to the usual port.
func TestHostThatStandsAlone(t *testing.T) {
	for name, want := range map[string]string{
		"NAS.example.": "nas.example", " nas.example ": "nas.example", "192.0.2.1": "192.0.2.1", "2001:DB8::1": "[2001:db8::1]", "[2001:db8::1]": "[2001:db8::1]", "fe80::1%eth0": "[fe80::1%eth0]", "münchen.example": "xn--mnchen-3ya.example",
		"nas.example:2222": "", "[2001:db8::1]:2222": "", "": "", "a b": "", "me@nas.example": "", "nas.example/x": "", "nas%2eexample": "", "https://nas.example": "",
	} {
		if got, _, err := Host(name); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: got %q, %v, want %q", name, got, err, want)
		}
	}
}
