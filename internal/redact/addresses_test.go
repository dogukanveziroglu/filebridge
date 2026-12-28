package redact

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strings"
	"testing"
)

// Nobody has told the Redactor about any of these keys.
func TestKeysInAddresses(t *testing.T) {
	const id = "0f0e0d0c-1111-2222-3333-444455556666"
	for _, test := range []struct{ name, in, want string }{
		{"SharePoint", `Get "https://contoso.sharepoint.com/_layouts/15/download.aspx?UniqueId=1&tempauth=v1.key": EOF`, `Get "https://contoso.sharepoint.com/_layouts/15/download.aspx?[redacted]": EOF`},
		{"a space in it", `Put "https://a.example/x?name=my file&sig=key": EOF`, `Put "https://a.example/x?[redacted]": EOF`},
		{"a quotation mark in it", `Put "https://a.example/x?name=\"my file\"&sig=key": EOF`, `Put "https://a.example/x?[redacted]": EOF`},
		{"in a text in quotes", `"Put \"https://a.example/x?name=\\\"my file\\\"&sig=key\": EOF"`, `"Put \"https://a.example/x?[redacted]\": EOF"`},
		{"without quotes", `new upload shard: https://a.example/x?sig=key and more`, `new upload shard: https://a.example/x?[redacted] and more`},
		{"XML", `<Url>https://a.example/x?sig=key</Url><Code>403</Code>`, `<Url>https://a.example/x?[redacted]</Url><Code>403</Code>`},
		{"two", `"https://a.example/?key" "HTTPS://b.example/?key"`, `"https://a.example/?[redacted]" "HTTPS://b.example/?[redacted]"`},
		{"an own port", `http://[::1]:8080/a?key: EOF`, `http://[::1]:8080/a?[redacted] EOF`},
		{"OneDrive", `Put "https://sn3302.up.1drv.com/up/key": EOF`, `Put "https://sn3302.up.1drv.com/[redacted]": EOF`},
		{"Box", `Get "https://dl.boxcloud.com/d/1/key/download": EOF`, `Get "https://dl.boxcloud.com/[redacted]": EOF`},
		{"pCloud", `Get "https://p-def3.pcloud.com/key/a.bin": EOF`, `Get "https://p-def3.pcloud.com/[redacted]": EOF`},
		{"1Fichier", `Get "https://a-1.1fichier.com/key": EOF`, `Get "https://a-1.1fichier.com/[redacted]": EOF`},
		{"Google Photos", `Get "https://lh3.googleusercontent.com/lr/key=d": EOF`, `Get "https://lh3.googleusercontent.com/[redacted]": EOF`},
		{"Yandex", `Get "https://downloader.disk.yandex.ru/disk/key/a?uid=0": EOF`, `Get "https://downloader.disk.yandex.ru/[redacted]?[redacted]": EOF`},
		{"Yandex, further on", `Get "https://s1.storage.yandex.net/rdisk/key": EOF`, `Get "https://s1.storage.yandex.net/[redacted]": EOF`},
		{"OpenDrive", `Get "https://dev.opendrive.com/api/v1/folder/list.json/key/0": EOF`, `Get "https://dev.opendrive.com/api/v1/folder/list.json/[redacted]": EOF`},
		{"the log of OpenDrive", `Starting OpenDrive session with ID: key`, `Starting OpenDrive session with ID: [redacted]`},
		{"Seafile", `file not found 'https://sea.example/seafhttp/files/` + id + `/a.bin'`, `file not found 'https://sea.example/seafhttp/files/[redacted]/a.bin'`},
		{"Seafile on its own port", `Post "http://sea.example:8082/upload-api/` + id + `": EOF`, `Post "http://sea.example:8082/upload-api/[redacted]": EOF`},
		{"Quatrix", `Post "https://me.quatrix.example/upload/chunked/key": EOF`, `Post "https://me.quatrix.example/upload/chunked/[redacted]": EOF`},
		{"a direct link", `Get "https://s1.example/d/` + strings.Repeat("k3y", 12) + `/a.bin": EOF`, `Get "https://s1.example/d/[redacted]/a.bin": EOF`},
		{"ownCloud", `Patch "https://oc.example/data/eyJhbGciOiJIUzI1NiJ9.eyJ0YXJnZXQiOiJ4In0.k-e_y": EOF`, `Patch "https://oc.example/data/[redacted]": EOF`},

		{"no key", `Get "https://nas.example/dav/a.bin": EOF`, `Get "https://nas.example/dav/a.bin": EOF`},
		{"nothing behind it", `it begins with http://localhost:53682/?`, `it begins with http://localhost:53682/?`},
		{"a question", `Did you mean https://nas.example? Then try again`, `Did you mean https://nas.example? Then try again`},
		{"a manual", `see https://rclone.org/onedrive/#pre-authenticated-urls`, `see https://rclone.org/onedrive/#pre-authenticated-urls`},
		{"a folder", `Get "https://nas.example/d/holiday/a.jpg": EOF`, `Get "https://nas.example/d/holiday/a.jpg": EOF`},
		{"no address", `what? "a": b?c=d`, `what? "a": b?c=d`},
	} {
		if got := New().String(test.in); got != test.want {
			t.Errorf("%s: got\n%s\nwant\n%s", test.name, got, test.want)
		}
	}
}

// A server escapes its answer, and each library that passes it on can do that once more.
func TestKeysInEscapedAddresses(t *testing.T) {
	const address = `https://a.example/x?a=first-key&sig=last-key`
	asJSON, err := json.Marshal(map[string]string{"error": address})
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string]string{
		"JSON":        string(asJSON),
		"PHP":         strings.ReplaceAll(string(asJSON), "/", `\/`),
		"HTML":        html.EscapeString(address),
		"quoted":      fmt.Sprintf("%q", &url.Error{Op: "Get", URL: address, Err: fmt.Errorf("EOF")}),
		"with a word": "x" + address,
	}
	for name, text := range forms {
		for level := range maxLevels {
			got := New().String("before " + text + " after")
			if strings.Contains(got, "-key") || !strings.Contains(got, "a.example") || !strings.HasPrefix(got, "before ") || !strings.HasSuffix(got, " after") {
				t.Errorf("%s, escaped %d times: %s", name, level, got)
			}
			text = fmt.Sprintf("%q", text)
		}
	}
	// A secret that is known hides too, and shares the mask.
	if got := with("last-key").String("last-key " + address); got != "[redacted] https://a.example/x?[redacted]" {
		t.Error(got)
	}
}
