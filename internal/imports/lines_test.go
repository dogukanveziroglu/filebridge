package imports

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// FTP takes a command in each line. A name from a file of somebody else must not bring one along.
func TestNoSecondLineInAValue(t *testing.T) {
	w := newWorld(t)
	fileZilla := func(element string) string {
		return `<FileZilla3><Servers><Server><Host>a.example</Host><Protocol>4</Protocol><User>me</User><Pass encoding="base64">b3Blbg==</Pass><Logontype>1</Logontype><Name>a</Name>` + element +
			`</Server></Servers></FileZilla3>`
	}
	own := func(connection string) string {
		return fmt.Sprintf(`{"filebridge": "connections", "version": 1, "connections": [{"key": "a", "label": "a", "type": "ftp", %s}]}`, connection)
	}
	for name, test := range map[string]struct {
		file  string
		state wire.ImportState
	}{
		"nothing special":       {fileZilla(""), wire.ImportReady},
		"a user of FileZilla":   {strings.Replace(fileZilla(""), "<User>me", "<User>me&#13;&#10;DELE x", 1), wire.ImportBlocked},
		"a folder of FileZilla": {fileZilla("<RemoteDir>1 0 8 a&#10;DELE x</RemoteDir>"), wire.ImportReady}, // without the folder
		"a user of WinSCP":      {"[Sessions\\a]\nHostName=a.example\nUserName=me%0D%0ADELE%20x\nFSProtocol=5\nPasswordPlain=x\n", wire.ImportBlocked},
		"a user of Cyberduck":   {"<plist><dict><key>Protocol</key><string>ftps</string><key>Hostname</key><string>a.example</string><key>Username</key><string>me\nDELE x</string></dict></plist>", wire.ImportBlocked},
		"an own user":           {own(`"options": {"host": "a.example", "explicit_tls": "true", "user": "me\r\nDELE x"}`), wire.ImportBlocked},
		"an own root":           {own(`"root": "/x\r\nDELE y", "options": {"host": "a.example", "explicit_tls": "true", "user": "me"}`), wire.ImportBlocked},
		"an own way":            {own(`"through": "\u001b[2J", "options": {"host": "a.example", "explicit_tls": "true", "user": "me"}`), wire.ImportBlocked},
		"an own start":          {own(`"start": "x\nDELE y", "options": {"host": "a.example", "explicit_tls": "true", "user": "me"}`), wire.ImportReady},
	} {
		e := w.from(wire.NewImport{Data: encoded(test.file)}).Entries[0]
		if e.State != test.state || strings.Contains(e.Root+e.Start, "DELE") {
			t.Errorf("%s: %+v", name, e)
		}
	}
}
