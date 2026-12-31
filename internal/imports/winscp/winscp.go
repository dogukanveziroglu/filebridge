// Package winscp reads the sites of WinSCP: WinSCP.ini, and what "Export/Backup Configuration" of WinSCP writes. It writes nothing and
// reads no other file.
package winscp

import (
	"bytes"
	"fmt"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/site"
)

const (
	name     = "WinSCP"
	sessions = `Sessions\`
	security = `Configuration\Security`
	usual    = "Default Settings" // for new sites, and none itself
	// onlyAWay is the type of an SSH server that only leads to others.
	onlyAWay = "ssh"
)

// Is reports whether a file is one of WinSCP.
func Is(data []byte) bool {
	text := decoded(data)
	return hasSection(text, sessions) || hasSection(text, `Configuration\Interface`) || hasSection(text, security)
}

// hasSection reports whether a section begins with a text.
func hasSection(text, begin string) bool {
	begin = strings.ToLower("[" + begin)
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), begin) {
			return true
		}
	}
	return false
}

// decoded returns the text of a file in the letters in which old and new versions write it.
func decoded(data []byte) string {
	units := func(high, low int) string {
		all := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			all = append(all, uint16(data[i+high])<<8|uint16(data[i+low]))
		}
		return string(utf16.Decode(all))
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		return units(1, 0)
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		return units(0, 1)
	}
	if data = bytes.TrimPrefix(data, []byte(mark)); utf8.Valid(data) {
		return string(data)
	}
	western, _ := charmap.Windows1252.NewDecoder().Bytes(data) // written by hand
	return string(western)
}

// mark stands in front of a text in UTF-8.
const mark = "\xEF\xBB\xBF"

// plain takes the codes such as %20 out of a name or a value. If that has other letters than those of English, new versions write it in
// UTF-8, with its mark in front of the whole. Without the mark, WinSCP takes each code for one letter of Western Europe, also if they would
// make sense together, and so does this. On a computer with other letters, they can have meant others: nobody can tell.
func plain(text string) string {
	var b, codes []byte
	inUTF8 := strings.HasPrefix(strings.ToUpper(text), "%EF%BB%BF")
	for i := 0; i < len(text); i++ {
		codes = append(codes[:0], text[i])
		if text[i] == '%' && i+2 < len(text) {
			if code, err := strconv.ParseUint(text[i+1:i+3], 16, 8); err == nil {
				i += 2
				if codes[0] = byte(code); code >= utf8.RuneSelf && !inUTF8 {
					codes, _ = charmap.Windows1252.NewDecoder().Bytes(codes)
				}
			}
		}
		b = append(b, codes...)
	}
	if inUTF8 {
		b = b[len(mark):]
	}
	return strings.ToValidUTF8(string(b), "")
}

// section is a part of the file with its values, by their names in small letters. They are not decoded yet.
type section struct {
	name   string
	values map[string]string
}

func (s section) text(key string) string { return plain(s.values[strings.ToLower(key)]) }

func (s section) number(key string, usual int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s.values[strings.ToLower(key)]))
	if err != nil {
		return usual
	}
	return n
}

func parse(text string) (all []section) {
	at := -1
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			all, at = append(all, section{trimmed[1 : len(trimmed)-1], map[string]string{}}), len(all)
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if !ok || at < 0 || key == "" || strings.HasPrefix(key, ";") {
			continue
		}
		if _, isThere := all[at].values[key]; !isThere { // as Windows reads such a file
			all[at].values[key] = value
		}
	}
	return all
}

// Read returns the sites of a file, in their order, and what has to be said about the file as a whole.
func Read(data []byte) (all []found.Connection, warnings []string, err error) {
	parts := parse(decoded(data))
	if len(parts) == 0 {
		return nil, nil, found.ErrInvalid
	}
	r := reader{keys: found.Keys{}}
	for _, s := range parts {
		if strings.EqualFold(s.name, security) {
			r.locked = r.locked || s.number("UseMasterPassword", 0) != 0
		}
	}
	workspaces, more := 0, 0
	for _, s := range parts {
		path, ok := cutPrefixFold(s.name, sessions)
		if !ok || plain(path) == usual {
			continue
		}
		switch {
		case s.number("IsWorkspace", 0) != 0: // what was open when WinSCP ended
			workspaces++
		case len(r.all) >= found.MaxConnections:
			more++
		default:
			r.site(s, path)
		}
	}
	if workspaces > 0 {
		warnings = append(warnings, fmt.Sprintf("Workspaces are left out, because they are tabs that were open and no sites (%d).", workspaces))
	}
	if more > 0 {
		warnings = append(warnings, fmt.Sprintf("The file has more than %d sites. %d were left out.", found.MaxConnections, more))
	}
	return r.all, warnings, nil
}

func cutPrefixFold(text, begin string) (string, bool) {
	if len(text) < len(begin) || !strings.EqualFold(text[:len(begin)], begin) {
		return "", false
	}
	return text[len(begin):], true
}

type reader struct {
	keys   found.Keys
	all    []found.Connection
	locked bool // the passwords, with a master password
}

// The numbers of WinSCP for the kinds of servers.
const (
	onlySCP = 0
	sftp    = 1
	noSCP   = 2 // SFTP, and not SCP if the server lacks it
	ftp     = 5
	webdav  = 6
	s3      = 7
)

// The numbers for the encryption of FTP. For WebDAV and S3, everything but the first one is https.
const (
	noTLS     = 0
	fromStart = 1
)

func (r *reader) site(v section, path string) {
	names := strings.Split(plain(path), "/") // no name of WinSCP has a slash in it
	for i, part := range names {
		names[i] = strings.TrimSpace(part)
	}
	c := found.Connection{Name: names[len(names)-1], Folder: names[:len(names)-1], Note: strings.TrimSpace(v.text("Note"))}
	c.Key = r.keys.Free(c.Folder, c.Name)
	s := site.Site{Host: v.text("HostName"), Port: v.text("PortNumber"), User: v.text("UserName"), Path: v.text("RemoteDirectory"), Program: name}
	s.Password, s.NoPassword = r.password(v, "Password", s.User+s.Host)
	encrypted := v.number("Ftps", noTLS) != noTLS
	kind := v.number("FSProtocol", sftp)
	switch kind {
	case sftp, noSCP, onlySCP:
		s.Kind = site.SFTP
		s.KeyFile = v.text("PublicKeyFile") // it has the private key
		if kind == onlySCP {
			c.Notes = append(c.Notes, found.Note{Code: found.NotDecided, Message: "WinSCP uses SCP there, and filebridge SFTP. Most of these servers have both."})
		}
	case ftp:
		switch {
		case !encrypted:
			s.Kind = site.FTP
		case v.number("Ftps", noTLS) == fromStart:
			s.Kind = site.FTPS
		default:
			s.Kind = site.FTPES
		}
		s.Anonymous = s.User == "anonymous" && s.Password == ""
	case webdav:
		if s.Kind = site.WebDAVPlain; encrypted {
			s.Kind = site.WebDAV
		}
	case s3:
		if s.Kind = site.S3Plain; encrypted {
			s.Kind = site.S3
		}
		s.Region, s.PathStyle = v.text("S3DefaultRegion"), v.number("S3UrlStyle", 0) == 1
		if v.number("S3CredentialsEnv", 0) != 0 {
			s.User, s.Password = "", ""
			s.NoPassword = "WinSCP takes it from the settings of AWS on that computer. Enter it here."
		}
	default:
		c.Block(found.Unknown, "", "It is for a kind of server that filebridge does not know (number %d of WinSCP).", kind)
		r.all = append(r.all, c)
		return
	}
	s.Into(&c)
	c.DownloadTo = v.text("LocalDirectory")
	r.leaveOut(v, kind, &c)
	if v.number("Tunnel", 0) != 0 {
		r.tunnel(v, &c)
	} else {
		r.proxy(v, &c)
	}
	r.all = append(r.all, c)
}

// tunnel adds the server on the way to another one as a connection of its own. A proxy leads to that one.
func (r *reader) tunnel(v section, c *found.Connection) {
	if c.Type != "sftp" {
		c.Block(found.Jump, "", "WinSCP reaches it through a tunnel over another server. filebridge does that only for servers with SFTP.")
		return
	}
	way := found.Connection{Name: c.Name + " (tunnel)", Folder: c.Folder}
	way.Key = r.keys.Free(way.Folder, way.Name)
	s := site.Site{Kind: site.SFTP, Host: v.text("TunnelHostName"), Port: v.text("TunnelPortNumber"), User: v.text("TunnelUserName"),
		KeyFile: v.text("TunnelPublicKeyFile"), Program: name}
	s.Password, s.NoPassword = r.password(v, "TunnelPassword", s.User+s.Host)
	s.Into(&way)
	if key := v.text("TunnelHostKey"); key != "" {
		way.LeaveOut("host_keys", "WinSCP takes only one key for this server: %s. filebridge asks you when it sees the one of the server. Compare the two.", found.Shown(key))
	}
	r.proxy(v, &way)
	way.Type = onlyAWay
	c.Through = way.Key
	r.all = append(r.all, way)
}

// The numbers for the kinds of proxies.
const (
	noProxy = 0
	socks5  = 2
	http    = 3
)

// proxy takes a proxy over. Without it, the connection would go around it, and perhaps to another server with the same name.
func (r *reader) proxy(v section, c *found.Connection) {
	method := v.number("ProxyMethod", noProxy)
	if c.Type == "ftp" && v.number("FtpProxyLogonType", 0) != 0 { // a server for FTP that is told in its own language where to go on
		c.Block(found.Jump, "", "WinSCP reaches it through a proxy for FTP, and filebridge cannot do that for this kind of proxy.")
		return
	}
	if method == noProxy {
		return
	}
	if c.Type != "sftp" && c.Type != "ftp" || method != socks5 && method != http {
		c.Block(found.Jump, "", "WinSCP reaches it through a proxy, and filebridge cannot do that for this kind of server or of proxy.")
		return
	}
	host, port, user := v.text("ProxyHost"), v.number("ProxyPort", 80), v.text("ProxyUsername")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]") // of an address of IPv6
	if host == "" || !found.Readable(host) || strings.ContainsAny(host, "/@?#[] ") || port < 1 || port > math.MaxUint16 {
		c.Block(found.BadValue, "", "WinSCP reaches it through a proxy, and the file does not say where that is.")
		return
	}
	if method == socks5 && strings.Contains(user, ":") {
		// The address of such a proxy ends the user there, and the rest of the name would be a part of the password.
		c.Block(found.BadValue, "", "WinSCP signs in at a proxy for it with a user who has a colon in the name, and filebridge cannot do that.")
		return
	}
	address, login := net.JoinHostPort(host, strconv.Itoa(port)), ""
	if user != "" {
		password, why := r.password(v, "ProxyPassword", user+host)
		if password == "" {
			c.Block(found.BadValue, "", "WinSCP signs in at a proxy for it. %s Add it as a new connection.", strings.Replace(why, " Enter it here.", "", 1))
			return
		}
		login = user + ":" + password + "@"
	}
	if method == socks5 {
		c.Options["socks_proxy"] = login + address
		return
	}
	if user != "" {
		password, _ := r.password(v, "ProxyPassword", user+host)
		login = url.UserPassword(user, password).String() + "@"
	}
	c.Options["http_proxy"] = "http://" + login + address
}

// leaveOut names the settings of a site that do something and that filebridge does not have.
func (r *reader) leaveOut(v section, kind int, c *found.Connection) {
	if v.text("EncryptKey") != "" || v.text("EncryptKeyPlain") != "" {
		c.Block(found.NotDecided, "", "WinSCP encrypts the files there with a key of its own. filebridge cannot open them, and what it uploads would not be encrypted.")
	}
	if kind == ftp && v.number("FtpPasvMode", 1) == 0 {
		c.LeaveOut("", "Active mode is left out: filebridge opens every connection itself, as almost all servers want it.")
	}
	if kind == ftp && v.text("FtpAccount") != "" {
		c.LeaveOut("", "The account that some FTP servers want beside the user is left out, because filebridge cannot send it.")
	}
	if v.text("PostLoginCommands") != "" {
		c.LeaveOut("", "The commands that WinSCP sends after the sign-in are left out.")
	}
	if v.text("SftpServer") != "" && slices.Contains([]int{sftp, noSCP, onlySCP}, kind) {
		c.LeaveOut("", "The command with which WinSCP starts SFTP at the server is left out: %s", found.Shown(v.text("SftpServer")))
	}
	if v.text("TlsCertificateFile") != "" {
		c.LeaveOut("", "The certificate with which WinSCP shows who you are is left out. If the server wants it, the connection will not work.")
	}
	if v.number("TimeDifference", 0) != 0 || strings.Contains(v.text("TimeDifference"), ".") {
		c.LeaveOut("", "The shift of the times is left out.")
	}
}

// password returns a password of a site, or why it does not come.
func (r *reader) password(v section, key, account string) (password, why string) {
	if typed := v.text(key + "Plain"); typed != "" { // written by hand, or for a script
		return typed, ""
	}
	stored := strings.TrimSpace(v.values[strings.ToLower(key)])
	switch {
	case stored == "":
		return "", "WinSCP asks for the password each time. Enter it here."
	case r.locked:
		return "", "The password is locked with the master password of WinSCP, and filebridge cannot open that. Enter it here."
	}
	if password, ok := unscramble(stored, account); ok {
		return password, ""
	}
	return "", "The password in the file cannot be read. Enter it here."
}
