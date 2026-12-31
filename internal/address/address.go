// Package address reads what people type, paste or drop, and writes addresses. It asks no server. A password can be in every text that it
// gets, so no error repeats one. See docs/design/connections.md, section 3.
package address

import (
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Place is what an address means.
type Place struct {
	// Types are the providers that can be meant, the most likely first. There is none for a saved connection.
	Types []string
	// Connection is the name or the id of a saved connection. For this computer, it is wire.LocalID.
	Connection string
	Options    map[string]string // never with a secret
	// Root and Path are names as the server has them. Path is relative to Root. For WebDAV and web pages, both are in the option url.
	Root, Path string
	FromHome   bool // the path begins in the home folder of the user
	// LeftOut are secrets that the address has: Password or KeyID.
	LeftOut []string
	Notes   []wire.ImportNote
}

// What can be in Place.LeftOut.
const (
	Password = "password"
	KeyID    = "access_key_id" // some services use the key id of S3 as a part of the secret
)

// The codes of the notes.
const (
	EncryptedNow = "encrypted_now" // plain FTP, which filebridge encrypts
	TwoWays      = "two_ways"      // programs understand this address in different ways
	OtherLetters = "other_letters" // the name of the server can look like another one
	RestLeftOut  = "rest_left_out" // what stands behind a ? or #
)

const longest = 8 << 10 // bytes

// The providers that an address can lead to.
const (
	sftp   = "sftp"
	ftp    = "ftp"
	webdav = "webdav"
	web    = "http"
	smb    = "smb"
	s3     = "s3"
)

// usualPorts are those that nobody has to write.
var usualPorts = map[string]string{sftp: "22", ftp: "21", smb: "445", "https": "443", "http": "80"}

// implicitTLS is the port at which FTP is encrypted from the first byte.
const implicitTLS = "990"

var scheme = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]+)://`)

// HasScheme reports whether a text begins like sftp://. Nothing else can be meant by it then. One letter is a drive of Windows, as in C://Users,
// where the second slash means nothing.
func HasScheme(text string) bool { return scheme.MatchString(text) }

// problem is an error about what somebody has typed.
func problem(format string, args ...any) error {
	return wire.Errorf(wire.CodeOptionInvalid, format, args...).WithField("address")
}

// Read says what an address means. The error is option_invalid.
func Read(text string) (Place, error) {
	p, err := read(strings.TrimSpace(text))
	if err != nil {
		return Place{}, err
	}
	return p, nil
}

func read(text string) (Place, error) {
	switch {
	case text == "":
		return Place{}, problem("the address is empty")
	case len(text) > longest:
		return Place{}, problem("the address is too long")
	case !isText(text):
		return Place{}, problem("the address has characters in it that no address can have")
	}
	if begin := scheme.FindStringSubmatch(text); begin != nil {
		return withScheme(strings.ToLower(begin[1]), text[len(begin[0]):])
	}
	if len(text) > 4 && strings.EqualFold(text[:4], "s3:/") {
		return withScheme(s3, text[4:])
	}
	if share, ok := strings.CutPrefix(text, `\\`); ok {
		host, folder, _ := strings.Cut(strings.ReplaceAll(share, `\`, "/"), "/")
		if strings.Contains(host, "@") || strings.Contains(host, ":") && strings.Contains(folder, "@") { // or a password would be a folder
			return Place{}, problem("the name of the server in the address is not right")
		}
		return serverPlace(smb, host, "", "/"+strings.ReplaceAll(folder, "%", "%25")) // Windows knows no codes there
	}
	if text == "~" || strings.HasPrefix(text, "~/") || strings.HasPrefix(text, "/") {
		return here(text, strings.HasPrefix(text, "~"))
	}
	if len(text) > 6 && strings.EqualFold(text[:7], "mailto:") {
		return Place{}, problem("this is the address of a person and not of a server")
	}
	return bare(text)
}

func isText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}

func here(folder string, fromHome bool) (Place, error) {
	below, err := tidy(strings.TrimPrefix(folder, "~"))
	return Place{Connection: wire.LocalID, Path: below, FromHome: fromHome}, err
}

const twoEnds = "nobody can tell where a password ends in this address; leave the password out, and write @ as %%40 in the name of a folder"

// withScheme reads what stands behind "sftp://" or the like.
func withScheme(name, rest string) (Place, error) {
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	// In sftp://a:1/b@c, "a" can be the server, or a user whose password has a slash in it.
	if at := strings.LastIndex(rest, "@"); at > end && strings.Contains(rest[:at], ":") {
		return Place{}, problem(twoEnds)
	}
	server, folder := rest[:end], rest[end:]
	login := ""
	if at := strings.LastIndex(server, "@"); at >= 0 {
		login, server = server[:at], server[at+1:]
	}
	user, password, _ := strings.Cut(login, ":")
	user, ok := decoded(user)
	if !ok || !isText(user) {
		return Place{}, problem("the name of the user in the address is not right")
	}

	var p Place
	var err error
	switch name {
	case "sftp", "ssh":
		p, err = serverPlace(sftp, server, user, folder)
	case "ftp", "ftps", "ftpes":
		p, err = ftpPlace(name, server, user, folder)
	case "davs", "webdavs", "https", "dav", "http":
		p, err = webPlace(name, server, user, folder)
	case "smb":
		p, err = serverPlace(smb, server, user, folder)
	case "s3":
		p, err = s3Place(login != "", server, folder)
		if user != "" {
			p.LeftOut = append(p.LeftOut, KeyID)
		}
	case "file":
		if server != "" && server != "localhost" {
			return Place{}, problem("this address leads to a file of another computer; write how to reach that one, such as sftp:// or smb://")
		}
		if folder, ok = decoded(folder); !ok {
			return Place{}, problem("the path in the address is not valid text")
		}
		p, err = here(folder, false)
	default:
		return Place{}, problem("filebridge does not know addresses that begin like this one; it knows sftp://, ftps://, ftp://, davs://, https://, smb:// and s3://")
	}
	if err != nil {
		return Place{}, err
	}
	if password != "" {
		p.LeftOut = append(p.LeftOut, Password)
	}
	return p, nil
}

// serverPlace is for all but web pages and S3. A path from the home folder begins with /~.
func serverPlace(typ, server, user, folder string) (Place, error) {
	host, port, notes, err := splitHost(server)
	if err != nil {
		return Place{}, err
	}
	p := Place{Types: []string{typ}, Options: map[string]string{"host": host}, Notes: notes}
	if port != "" && port != usualPorts[typ] {
		p.Options["port"] = port
	}
	if domain, name, ok := strings.Cut(user, ";"); ok && typ == smb {
		user = name
		if domain != "" {
			p.Options["domain"] = domain
		}
	}
	if user != "" {
		p.Options["user"] = user
	}
	if strings.ContainsAny(folder, "?#") && !strings.HasPrefix(folder, "/") {
		return Place{}, problem("the name of the server in the address is not right")
	}
	if typ != smb { // where a path always begins with a share
		if p.FromHome = folder == "" || folder == "/~" || strings.HasPrefix(folder, "/~/"); p.FromHome {
			folder = strings.TrimPrefix(folder, "/~")
		} else {
			p.Root = "/"
		}
	}
	folder, ok := decoded(folder)
	if !ok {
		return Place{}, problem("the path in the address is not valid text")
	}
	p.Path, err = tidy(folder)
	return p, err
}

// ftpPlace reads an address of FTP. Whatever its name is, the port says how it is encrypted.
func ftpPlace(name, server, user, folder string) (Place, error) {
	p, err := serverPlace(ftp, server, user, folder)
	if err != nil {
		return p, err
	}
	if _, port, _, _ := splitHost(server); name == "ftps" && port == "" {
		p.Options["port"] = implicitTLS
		p.Notes = append(p.Notes, wire.ImportNote{Code: TwoWays, Field: "port",
			Message: "filebridge encrypts this connection from the first byte, at port 990. To some programs, ftps:// means port 21, where the encryption begins later. If the server does not answer, write ftpes:// in its place."})
	}
	if p.Options["port"] == implicitTLS {
		p.Options["tls"] = "true"
		return p, nil
	}
	p.Options["explicit_tls"] = "true"
	if name == "ftp" {
		p.Notes = append(p.Notes, wire.ImportNote{Code: EncryptedNow, Field: "explicit_tls",
			Message: "filebridge encrypts this connection. If the server cannot do that, it will not work."})
	}
	return p, nil
}

// webPlace reads an address of WebDAV or of a web page. All of it is the option url, because nobody can see where a service begins.
func webPlace(name, server, user, folder string) (Place, error) {
	host, port, notes, err := splitHost(server)
	if err != nil {
		return Place{}, err
	}
	protocol := "https"
	if name == "http" || name == "dav" {
		protocol = "http"
	}
	if port != "" && port != usualPorts[protocol] {
		host += ":" + port
	}
	p := Place{Types: []string{webdav}, Notes: notes}
	if !strings.HasPrefix(folder, "/") && folder != "" && name != "http" && name != "https" {
		return Place{}, problem("the name of the server in the address is not right")
	}
	if name == "http" || name == "https" {
		if user == "" { // a list of files on a web page knows no users
			p.Types = append(p.Types, web)
		}
		if end := strings.IndexAny(folder, "?#"); end >= 0 {
			folder = folder[:end]
			p.Notes = append(p.Notes, wire.ImportNote{Code: RestLeftOut, Field: "url",
				Message: "What stands behind the ? or # in the address was left out, because it names no folder."})
		}
	}
	clean, ok := decoded(folder)
	if !ok || strings.ContainsFunc(clean, unicode.IsControl) {
		return Place{}, problem("the path in the address is not valid text")
	}
	if _, err := tidy(clean); err != nil {
		return Place{}, err
	}
	host = strings.ReplaceAll(host, "%", "%25") // in front of the name of a network card
	p.Options = map[string]string{"url": protocol + "://" + host + strings.TrimSuffix(encoded(folder), "/")}
	if user != "" {
		p.Options["user"] = user
	}
	return p, nil
}

var bucketName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// s3Place reads an address of S3. Without a login and a port, its first part is a bucket at Amazon. The bucket is the root: many keys can
// open only one, and a connection to all of them would not work then.
func s3Place(hasLogin bool, server, folder string) (Place, error) {
	p := Place{Types: []string{s3}}
	folder, ok := decoded(folder)
	if !ok {
		return Place{}, problem("the path in the address is not valid text")
	}
	// Two slashes in a row and a dot are names of their own there, also at both ends, so without them it would be another folder.
	hasEmpty := strings.Contains(folder, "//")
	if folder = strings.Trim(folder, "/"); hasEmpty || folder != "" && path.Clean("/"+folder) != "/"+folder {
		return Place{}, problem("the path in the address has an empty name, . or .. in it; write the address of the bucket, and open the folder there")
	}
	if !hasLogin && !strings.Contains(server, ":") {
		if !bucketName.MatchString(server) {
			return Place{}, problem("the name of the bucket in the address is not right; for a server of your own, write its port too, as in s3://nas.example:443/bucket")
		}
		p.Options, p.Root, p.Path = map[string]string{"provider": "AWS"}, server, folder
		return p, nil
	}
	host, port, notes, err := splitHost(server)
	if err != nil {
		return Place{}, err
	}
	if port != "" && port != usualPorts["https"] {
		host += ":" + port
	}
	p.Options, p.Notes = map[string]string{"provider": "Other", "endpoint": "https://" + host}, notes
	p.Root, p.Path, _ = strings.Cut(folder, "/")
	return p, nil
}

// bare reads what has no scheme: a server for SSH, or a saved connection by its name. As in the commands of SSH, its path is written as it
// is, without codes such as %20.
func bare(text string) (Place, error) {
	login, rest, password := "", text, ""
	at := strings.LastIndex(text, "@")
	if at >= 0 {
		login, rest = text[:at], text[at+1:]
		if strings.ContainsAny(login, "/?#") {
			return Place{}, problem(twoEnds)
		}
		login, password, _ = strings.Cut(login, ":")
		// In a@b:c@d, "c" can be a folder at the server b, or a password for the server d. In a:b@c:d@e, "d" can be both too.
		if _, behind, _ := strings.Cut(password, "@"); password != "" && (strings.Contains(login, "@") || strings.Contains(behind, ":")) {
			return Place{}, problem(twoEnds)
		}
	}
	split := strings.Index(rest, ":")
	if strings.HasPrefix(rest, "[") {
		if end := strings.Index(rest, "]:"); end >= 0 {
			split = end + 1
		} else {
			split = -1
		}
	}
	server, folder, isPort := rest, "", false
	if split >= 0 {
		server, folder = rest[:split], rest[split+1:]
		if _, err := strconv.ParseUint(folder, 10, 16); err == nil {
			server, folder, isPort = rest, "", true
		} else if at < 0 && !strings.HasPrefix(server, "[") {
			below, err := tidy(folder)
			return Place{Connection: server, Path: below}, err
		}
	}
	if strings.ContainsAny(server, `/\`) {
		return Place{}, problem("write what kind of server it is in front of the address, such as sftp:// or https://")
	}
	host, port, notes, err := splitHost(server)
	if err != nil {
		return Place{}, err
	}
	p := Place{Types: []string{sftp}, Options: map[string]string{"host": host}, Notes: notes}
	if port != "" && port != usualPorts[sftp] {
		p.Options["port"] = port
	}
	if login != "" {
		p.Options["user"] = login
	}
	if password != "" {
		p.LeftOut = []string{Password}
	}
	if login != "" && isPort {
		p.Notes = append(p.Notes, wire.ImportNote{Code: TwoWays, Field: "port",
			Message: "filebridge takes the number behind the colon as the port. If you mean a folder with this name, write it as in sftp://nas.example/~/2222."})
	}
	if p.FromHome = !strings.HasPrefix(folder, "/"); !p.FromHome {
		p.Root = "/"
	} else if folder == "~" || strings.HasPrefix(folder, "~/") {
		folder = folder[1:]
	}
	p.Path, err = tidy(folder)
	return p, err
}

// Host reads the name of a server that stands alone, as in the settings of another program, and returns it in the form in which computers
// look it up. An IPv6 address needs no brackets there.
func Host(name string) (host string, notes []wire.ImportNote, err error) {
	if name = strings.TrimSpace(name); strings.Count(name, ":") > 1 && !strings.HasPrefix(name, "[") {
		name = "[" + name + "]"
	}
	if strings.Contains(name, "]:") || !strings.HasPrefix(name, "[") && strings.Contains(name, ":") || strings.Contains(name, "%") && !strings.HasPrefix(name, "[") {
		return "", nil, problem("the name of the server is not right")
	}
	host, _, notes, err = splitHost(name)
	return host, notes, err
}

// splitHost reads the name of a server and its port. The name comes back in the form in which computers look it up.
func splitHost(server string) (host, port string, notes []wire.ImportNote, err error) {
	host = server
	if strings.HasPrefix(server, "[") {
		end := strings.Index(server, "]")
		if end < 0 || server[end+1:] != "" && server[end+1] != ':' {
			return "", "", nil, problem("the name of the server in the address is not right")
		}
		host, port = server[:end+1], strings.TrimPrefix(server[end+1:], ":")
	} else if strings.Count(server, ":") > 1 {
		return "", "", nil, problem("the name of the server in the address is not right; an IPv6 address needs brackets, as in [2001:db8::1]")
	} else {
		host, port, _ = strings.Cut(server, ":")
	}
	if number, err := strconv.ParseUint(port, 10, 16); port != "" && (err != nil || number == 0) {
		return "", "", nil, problem("the port in the address is not a number from 1 to 65535")
	} else if port != "" {
		port = strconv.FormatUint(number, 10)
	}
	host, isValid := decoded(host)
	clean, isHost := cleanHost(host)
	if !isValid || !isHost {
		return "", "", nil, problem("the name of the server in the address is not right")
	}
	if strings.Contains(clean, "xn--") {
		shown, err := idna.Lookup.ToUnicode(clean)
		if err != nil {
			shown = clean
		}
		notes = append(notes, wire.ImportNote{Code: OtherLetters, Field: "host",
			Message: "The name of the server has letters that can look like others: “" + shown + "” is " + clean + ". Make sure that this is the server that you mean."})
	}
	return clean, port, notes, nil
}

var asciiHost = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)

// cleanHost returns the one form of a name or an IP address that all others mean. IPv6 is in brackets.
func cleanHost(host string) (string, bool) {
	if inner, ok := strings.CutPrefix(host, "["); ok {
		ip, err := netip.ParseAddr(strings.TrimSuffix(inner, "]"))
		return "[" + ip.String() + "]", err == nil && ip.Is6() && (ip.Zone() == "" || asciiHost.MatchString(strings.ToLower(ip.Zone())))
	}
	host = strings.TrimSuffix(host, ".")
	if strings.ContainsFunc(host, func(r rune) bool { return r >= utf8.RuneSelf }) || strings.Contains(strings.ToLower(host), "xn--") {
		var err error
		if host, err = idna.Lookup.ToASCII(host); err != nil {
			return "", false
		}
	}
	host = strings.ToLower(host)
	return host, len(host) <= 253 && asciiHost.MatchString(host)
}

// tidy returns a path without slashes at its ends and without empty names. It refuses "..": behind a link, that is another folder than
// people expect.
func tidy(folder string) (string, error) {
	var names []string
	for name := range strings.SplitSeq(folder, "/") {
		switch name {
		case "", ".":
		case "..":
			return "", problem("the path in the address has .. in it; write the name of the folder that you mean")
		default:
			names = append(names, name)
		}
	}
	return strings.Join(names, "/"), nil
}

// code returns the character that a text begins with, if it is written as %41.
func code(text string) (byte, bool) {
	if len(text) < 3 || text[0] != '%' {
		return 0, false
	}
	n, err := strconv.ParseUint(text[1:3], 16, 8)
	return byte(n), err == nil
}

// decoded replaces codes such as %41. A % that begins none stays, because people write names as they see them. ok is false if the result
// is no text.
func decoded(text string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c, isCode := code(text[i:])
		if isCode {
			i += 2
		} else {
			c = text[i]
		}
		b.WriteByte(c)
	}
	return b.String(), utf8.ValidString(b.String()) && !strings.Contains(b.String(), "\x00")
}

// Decoded returns an address with the characters that its codes stand for. It only shows how the path ends, such as with /%2e, because
// nobody can take it apart any more.
func Decoded(text string) string {
	text, _ = decoded(text)
	return text
}

// encoded writes everything as a code that the path of a web page cannot have as it is. The codes that are there stay.
func encoded(folder string) string {
	var b strings.Builder
	for i := range len(folder) {
		c := folder[i]
		_, isCode := code(folder[i:])
		if isCode || c < utf8.RuneSelf && (unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c))) || strings.IndexByte("-._~!$&'()*+,;=:/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
