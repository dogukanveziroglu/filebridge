// Package filezilla reads the sites of FileZilla: sitemanager.xml, and what "File, Export" of FileZilla writes. It writes nothing and
// reads no other file. Nobody has described the format as a whole: what is known of it is in docs/design/connections.md.
package filezilla

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/site"
	"github.com/dogukanveziroglu/filebridge/internal/imports/xmltree"
)

const (
	name       = "FileZilla"
	root       = "FileZilla3"
	maxFolders = 20 // in each other
)

// Is reports whether a file is one of FileZilla.
func Is(data []byte) bool { return bytes.Contains(data[:min(len(data), 4096)], []byte("<"+root)) }

// kinds are the numbers of FileZilla for the kinds of servers that filebridge has too. From 7 on, only FileZilla Pro writes them.
var kinds = map[int]site.Kind{
	0:  site.FTP, // encrypted if the server offers it
	1:  site.SFTP,
	3:  site.FTPS,
	4:  site.FTPES,
	6:  site.FTP,
	7:  site.S3,
	9:  site.WebDAV,
	10: site.AzureFiles,
	11: site.AzureBlob,
	13: site.GoogleStorage,
	14: site.GoogleDrive,
	15: site.Dropbox,
	16: site.OneDrive,
	17: site.B2,
	18: site.Box,
	19: site.WebDAVPlain,
}

// others are the kinds of which the file does not say all that filebridge needs, or that it does not have.
var others = map[int]string{
	2: "a web page", 5: "a web page", 8: "Storj", 12: "OpenStack Swift", 20: "Rackspace", 21: "Storj",
}

// The ways to sign in.
const (
	anonymous   = 0
	normal      = 1
	asks        = 2 // each time
	interactive = 3
	withAccount = 4
	withKey     = 5
)

// IsLocked reports whether passwords in a file are locked with a master password.
func IsLocked(data []byte) bool {
	file, err := xmltree.Parse(data)
	if err != nil {
		return false
	}
	return len((&reader{}).locks(file.Child("Servers"), 0)) > 0
}

// Read returns the sites of a file, in their order, and what has to be said about the file as a whole. If passwords in it are locked and
// the master password is missing or wrong, the error is found.ErrPassword, unless without is true: then they have to be entered.
func Read(data []byte, master string, without bool) (all []found.Connection, warnings []string, err error) {
	file, err := xmltree.Parse(data)
	if err != nil {
		return nil, nil, err
	}
	if file.Name != root {
		return nil, nil, found.ErrInvalid
	}
	servers := file.Child("Servers")
	r := &reader{keys: found.Keys{}}
	if locks := r.locks(servers, 0); len(locks) > 0 && !without {
		if r.key = openAny(locks, master); r.key == nil {
			return nil, nil, found.ErrPassword
		}
	}
	r.folder(servers, nil)
	if r.more > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("The file has %d sites. Only the first %d are here.", found.MaxConnections+r.more, found.MaxConnections))
	}
	if r.deep {
		r.warnings = append(r.warnings, fmt.Sprintf("Sites that lie in more than %d folders were left out.", maxFolders))
	}
	return r.all, r.warnings, nil
}

type reader struct {
	key      *masterKey
	keys     found.Keys
	all      []found.Connection
	warnings []string
	more     int
	deep     bool
}

// locks returns the public keys with which passwords are locked, each one once.
func (r *reader) locks(folder *xmltree.Node, depth int) (all []string) {
	if folder == nil || depth > maxFolders {
		return nil
	}
	for _, n := range folder.Children {
		switch pass := n.Child("Pass"); {
		case n.Name == "Folder":
			all = append(all, r.locks(n, depth+1)...)
		case n.Name == "Server" && pass != nil && pass.Attr["encoding"] == "crypt":
			all = append(all, pass.Attr["pubkey"])
		}
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func (r *reader) folder(folder *xmltree.Node, above []string) {
	if folder == nil {
		return
	}
	for _, n := range folder.Children {
		switch {
		case n.Name == "Folder" && len(above) == maxFolders:
			r.deep = true
		case n.Name == "Folder":
			r.folder(n, append(slices.Clip(above), strings.TrimSpace(n.Text)))
		case n.Name == "Server" && len(r.all) == found.MaxConnections:
			r.more++
		case n.Name == "Server":
			r.all = append(r.all, r.server(n, above))
		}
	}
}

func (r *reader) server(n *xmltree.Node, above []string) found.Connection {
	c := found.Connection{Name: n.Value("Name"), Folder: above, Note: strings.TrimSpace(textOf(n, "Comments"))}
	if c.Name == "" {
		c.Name = strings.TrimSpace(n.Text) // where old versions have it
	}
	if c.Name == "" {
		c.Name = n.Value("Host")
	}
	c.Key = r.keys.Free(above, c.Name)
	s := site.Site{Host: n.Value("Host"), Port: n.Value("Port"), User: n.Value("User"), Program: name}
	protocol, err := strconv.Atoi(orZero(n.Value("Protocol")))
	kind, known := kinds[protocol]
	switch what := others[protocol]; {
	case err != nil:
		c.Block(found.BadValue, "", "It does not say what kind of server it is for.")
		return c
	case known:
		s.Kind = kind
	case what == "a web page":
		c.Block(found.Unknown, "", "It is for %s, and FileZilla only downloads single files from there.", what)
		return c
	case what != "":
		c.Block(found.Unknown, "", "It is for %s, and the file does not say all that filebridge needs for that. Add it as a new connection.", what)
		return c
	default:
		c.Block(found.Unknown, "", "It is for a kind of server that filebridge does not know (number %d of FileZilla).", protocol)
		return c
	}
	r.signIn(n, &s, &c)
	s.Path = remoteDir(n.Value("RemoteDir"), &c)
	s.Into(&c)
	c.DownloadTo = n.Value("LocalDir")
	leaveOut(n, s.Kind, &c)
	return c
}

func orZero(value string) string {
	if value == "" {
		return "0"
	}
	return value
}

// textOf returns the text of an element with its line breaks.
func textOf(n *xmltree.Node, name string) string {
	if c := n.Child(name); c != nil {
		return strings.ReplaceAll(c.Text, "\r\n", "\n")
	}
	return ""
}

// signIn finds out how FileZilla signs in, and with which password.
func (r *reader) signIn(n *xmltree.Node, s *site.Site, c *found.Connection) {
	way, err := strconv.Atoi(orZero(n.Value("Logontype")))
	if err != nil {
		way = normal
	}
	switch pass := n.Child("Pass"); {
	case way == anonymous:
		s.Anonymous = true
		return
	case way == withKey && s.Kind == site.SFTP:
		s.KeyFile = n.Value("Keyfile")
		if s.KeyFile == "" {
			s.NoPassword = "FileZilla signs in with a key file there, and the file does not name it. Enter a password."
		}
		return
	case way == asks || way == interactive:
		s.NoPassword = "FileZilla asks for the password each time. Enter it here."
	case pass == nil || pass.Text == "":
	default:
		s.Password, s.NoPassword = r.password(pass)
	}
	if way == withAccount && n.Value("Account") != "" {
		c.LeaveOut("", "The account that some FTP servers want beside the user is left out, because filebridge cannot send it.")
	}
}

// password returns the password of a site, or why it does not come.
func (r *reader) password(pass *xmltree.Node) (password, why string) {
	switch encoding := pass.Attr["encoding"]; encoding {
	case "": // before version 3.13
		return pass.Text, ""
	case "base64":
		plain, err := bytesOf(pass.Text)
		if err != nil {
			return "", "The password in the file is damaged. Enter it here."
		}
		return string(plain), ""
	case "crypt":
		if r.key == nil {
			return "", "The password is locked with the master password of FileZilla. Enter the password of the server here."
		}
		if plain, ok := r.key.open(pass.Attr["pubkey"], pass.Text); ok {
			return plain, ""
		}
		return "", "The master password does not open the password of this site, perhaps because it is locked with an older one. Enter the password of the server here."
	default:
		return "", "The password is written in a way that filebridge does not know. Enter it here."
	}
}

// remoteDir reads the folder of a site. FileZilla writes it as a kind of system, the length of a prefix, and then each name with its
// length in front, as in "1 0 4 home 4 anna". On Windows, the length counts the units of UTF-16, and on other systems the characters.
func remoteDir(text string, c *found.Connection) string {
	if text == "" {
		return ""
	}
	system, rest, _ := strings.Cut(text, " ")
	prefix, rest, _ := strings.Cut(rest, " ")
	unix := []string{"0", "1", "8", "9"} // as well as nobody has said, and two that write a path in the same way
	if slices.Contains(unix, system) && prefix == "0" {
		for _, length := range []func(rune) int{func(rune) int { return 1 }, func(r rune) int { return max(1, utf16.RuneLen(r)) }} {
			if names, ok := inPieces(rest, length); ok {
				return "/" + strings.Join(names, "/")
			}
		}
	}
	c.LeaveOut("", "The folder in which it begins is left out, because it is not written as a path of Unix.")
	return ""
}

func inPieces(text string, length func(rune) int) (names []string, ok bool) {
	for text != "" {
		number, rest, _ := strings.Cut(text, " ")
		left, err := strconv.Atoi(number)
		if err != nil || left <= 0 {
			return nil, false
		}
		end := 0
		for left > 0 && end < len(rest) {
			r, size := utf8.DecodeRuneInString(rest[end:])
			end += size
			left -= length(r)
		}
		if left != 0 || end < len(rest) && rest[end] != ' ' {
			return nil, false
		}
		name := rest[:end]
		if strings.Contains(name, "/") {
			return nil, false
		}
		names, text = append(names, name), strings.TrimPrefix(rest[end:], " ")
	}
	return names, true
}

// leaveOut names the settings of a site that would do something and that filebridge does not have.
func leaveOut(n *xmltree.Node, kind site.Kind, c *found.Connection) {
	isFTP := kind == site.FTP || kind == site.FTPES || kind == site.FTPS
	if isFTP && n.Value("PasvMode") == "MODE_ACTIVE" {
		c.LeaveOut("", "Active mode is left out: filebridge opens every connection itself, as almost all servers want it.")
	}
	if encoding := n.Value("EncodingType"); encoding == "Custom" {
		c.LeaveOut("", "The letters %s are left out: filebridge takes all names for UTF-8.", found.Shown(n.Value("CustomEncoding")))
	}
	if offset := n.Value("TimezoneOffset"); offset != "" && offset != "0" {
		c.LeaveOut("", "The shift of the times by %s minutes is left out.", found.Shown(offset))
	}
	if most := n.Value("MaximumMultipleConnections"); most != "" && most != "0" {
		c.LeaveOut("", "The limit of %s connections at the same time is left out.", found.Shown(most))
	}
	if commands := n.Child("PostLoginCommands"); commands != nil && len(commands.Children) > 0 {
		c.LeaveOut("", "The commands that FileZilla sends after the sign-in are left out.")
	}
	folders := 0
	for _, child := range n.Children {
		if child.Name == "Bookmark" {
			folders++
		}
	}
	if folders > 0 {
		c.LeaveOut("", "Its bookmarks of folders are left out (%d).", folders)
	}
}
