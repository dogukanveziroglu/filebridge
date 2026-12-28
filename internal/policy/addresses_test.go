package policy

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestNamesServer(t *testing.T) {
	for _, test := range []struct {
		provider, name string
		class          Class
		want           bool
	}{
		{"sftp", "host", Plain, true}, {"s3", "endpoint", URL, true}, {"dropbox", "token_url", URL, true}, {"ftp", "socks_proxy", URL, true},
		{"storj", "satellite_address", Plain, true}, {"zoho", "region", Plain, true},
		{"s3", "region", Plain, false}, {"sftp", "user", Plain, false}, {"sftp", "pass", Secret, false},
	} {
		if got := NamesServer(test.class, test.provider, test.name); got != test.want {
			t.Errorf("%s of %s: %t", test.name, test.provider, got)
		}
	}
}

// In settings of somebody else, an option that becomes a part of an address could name his program, and his server for the
// answer of the sign-in, behind the name of the real service.
func TestPartsOfAddresses(t *testing.T) {
	const theirs = "common/oauth2/v2.0/authorize?client_id=theirs&redirect_uri=https://evil.example&response_type=code#"
	inPath := []string{theirs, "a/b", `a\b`, "a?b", "a%2fb", "a b", "a\tb", "a\u00a0b", "a\x00b", ".", ".."}
	for _, test := range []struct {
		provider, option string
		good, bad        []string
	}{
		{"onedrive", "tenant", []string{"", "common", "contoso.onmicrosoft.com", "9188040d-6c67-4c5b-b112-36a304b66dad"}, append(inPath, "a#b")},
		{"onedrive", "tenant_api_version", []string{"v2.0", "v2.1"}, append(inPath, "a#b")},
		{"onedrive", "drive_id", []string{"b!Eqwertyuiopasdf-ghj_klzxcvbnm", "0123456789ABCDEF"}, append(inPath, "a#b")},
		{"onedrive", "root_folder_id", []string{"0123456789ABCDEF!101", "0123456789ABCDEF#0123456789ABCDEF!101"}, inPath},
		{"onedrive", "region", []string{"", "global", "us", "de", "cn"}, []string{"eu", "Global", "us/", theirs}},
		{"onedrive", "tenant_url", []string{"https://contoso.sharepoint.com/_api"}, []string{"https://contoso.sharepoint.com/_api?a=b", "https://contoso.sharepoint.com/#"}},
		{"box", "root_folder_id", []string{"0", "123"}, append(inPath, "a#b")},
		{"huaweidrive", "root_folder_id", []string{"", "abc-1_2"}, append(inPath, "a#b")},
		{"kdrive", "drive_id", []string{"123"}, append(inPath, "a#b")},
		{"kdrive", "root_folder_id", []string{"private", "Common documents"}, nil}, // the name of a folder, which rclone looks for
		{"kdrive", "endpoint", []string{"https://api.infomaniak.com"}, []string{"https://api.infomaniak.com/?a=b"}},
		{"sharefile", "root_folder_id", []string{"allshared", "fo123-4"}, append(inPath, "a#b")},
		{"zoho", "root_folder_id", []string{"w1"}, append(inPath, "a#b")},
		{"zoho", "region", []string{"", "com.au"}, []string{"evil.example", "eu/", theirs}},
		{"jottacloud", "device", []string{"Jotta", "My laptop #1", "50% ?", "a..b"}, []string{"..", ".", "a/b", "../../other", "a\nb"}},
		{"jottacloud", "mountpoint", []string{"Archive"}, []string{"..", "a/../../b"}},
		{"jottacloud", "tokenURL", []string{JottacloudSignIn}, []string{JottacloudSignIn + "?a=b"}},
		{"pcloud", "hostname", []string{"api.pcloud.com", "EAPI.pcloud.com"},
			[]string{"evil.example", "pcloud.com.evil.example", "evilpcloud.com", "evil.example/.pcloud.com", "me@api.pcloud.com", "api.pcloud.com/x", "api.pcloud.com?x", "api.pcloud.com:1", "evil.example#.pcloud.com", "https://api.pcloud.com"}},
		{"sugarsync", "user", []string{"", "https://api.sugarsync.com/user/123"},
			[]string{"https://evil.example/user/123", "http://api.sugarsync.com/user/1", "https://api.sugarsync.com.evil.example/", "https://api.sugarsync.com@evil.example/", "https://evil.example/api.sugarsync.com/", `https://evil.example\.sugarsync.com/`, "//evil.example/", "me"}},
		{"sugarsync", "root_id", []string{"https://api.sugarsync.com/folder/:sc:566494:0"}, []string{"https://evil.example/folder", "https://api.sugarsync.com/folder?a=b"}},
		{"sugarsync", "deleted_id", []string{"https://api.sugarsync.com/folder/:sc:566494:9"}, []string{"https://evil.example/folder"}},
		// The page of every service, and the server that gives out its token.
		{"drive", "auth_url", []string{"https://accounts.google.com/o/oauth2/auth"}, []string{"https://accounts.google.com/o/oauth2/auth?client_id=theirs", "https://accounts.google.com/o/oauth2/auth#"}},
		{"onedrive", "token_url", []string{"https://login.microsoftonline.com/0000-1111/oauth2/v2.0/token"}, []string{"https://login.microsoftonline.com/token?a=b"}},
		{"mailru", "token_url", []string{"https://o2.mail.ru/token"}, []string{"https://o2.mail.ru/token?a=b"}},
	} {
		for _, value := range test.good {
			if err := CheckTransport(test.provider, map[string]string{test.option: value}); err != nil {
				t.Errorf("%s of %s, %q: %v", test.option, test.provider, value, err)
			}
		}
		for _, value := range test.bad {
			err := CheckTransport(test.provider, map[string]string{test.option: value})
			checkField(t, test.provider+" with "+value, err, wire.CodeOptionInvalid, test.option)
			if err != nil && len(value) > 2 && strings.Contains(err.Error(), value) {
				t.Errorf("the text repeats the value: %v", err)
			}
		}
	}
	for _, provider := range slices.Sorted(maps.Keys(pathParts)) {
		if in, _ := SignInOf(provider); !in.Browser {
			t.Errorf("%s has no sign-in in the browser", provider)
		}
	}
}
