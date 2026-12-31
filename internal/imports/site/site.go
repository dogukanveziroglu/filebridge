// Package site has what the programs for file transfers have in common: a kind of server, its address, a user, a password and a folder.
// It says how filebridge writes that, so the readers of the files only have to know their files.
package site

import (
	"cmp"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/address"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

// Kind is a kind of server, together with the way in which the other program encrypts the connection.
type Kind int

// The kinds that filebridge has too.
const (
	SFTP        Kind = iota + 1
	FTP              // without encryption, or only if the server offers it
	FTPES            // encrypted after AUTH TLS
	FTPS             // encrypted from the first byte
	WebDAV           // https
	WebDAVPlain      // http
	S3
	S3Plain
	SMB
	B2
	AzureBlob
	AzureFiles
	GoogleStorage
	GoogleDrive
	OneDrive
	Dropbox
	Box
)

// Site is one entry of another program.
type Site struct {
	Kind Kind
	Host string
	Port string // "" or "0" for the usual one
	User string
	// Password is the one in the file. Without one, NoPassword says why, for the person who has to enter it.
	Password, NoPassword string
	// Anonymous is true if nobody signs in.
	Anonymous bool
	KeyFile   string // for SFTP, with its path as it stands in the file
	Region    string // of S3
	PathStyle bool   // the bucket of S3 is a folder and no part of the name of the server
	Vendor    string // of WebDAV, as rclone names it
	Path      string // the folder that the program shows first, "" if it names none
	Below     string // for WebDAV, if Path is where the service begins: the folder in there that the program shows first
	Program   string // its name, for texts
}

// The options of rclone that have a secret, by the kind.
func (k Kind) secret() string {
	switch k {
	case S3, S3Plain:
		return "secret_access_key"
	case B2, AzureBlob, AzureFiles:
		return "key"
	}
	return "pass"
}

// usualPorts are those that nobody has to write.
var usualPorts = map[Kind]string{SFTP: "22", FTP: "21", FTPES: "21", FTPS: "", WebDAV: "443", WebDAVPlain: "80", S3: "443", S3Plain: "80", SMB: "445",
	B2: "443", AzureBlob: "443", AzureFiles: "443"}

// Into fills in a connection.
func (s Site) Into(c *found.Connection) {
	if c.Options == nil {
		c.Options = map[string]string{}
	}
	port, ok := s.port()
	if !ok {
		c.Block(found.BadValue, "port", "The port is not a number from 1 to 65535.")
	}
	switch s.Kind {
	case GoogleDrive, OneDrive, Dropbox, Box: // where the account is the sign-in
		s.service(c)
		return
	}
	host := ""
	if s.Host != "" || s.needsHost() {
		var err error
		if host, c.Notes, err = s.host(c.Notes); err != nil {
			c.Block(found.BadValue, "host", "It has no name of a server that filebridge can use.")
		}
	}
	switch s.Kind {
	case SFTP, FTP, FTPES, FTPS:
		s.server(c, host, port)
		s.fromHome(c)
	case SMB:
		s.server(c, host, port)
		c.Start = s.folder(c, s.Path)
	case WebDAV, WebDAVPlain:
		s.web(c, host, port)
	case S3, S3Plain:
		s.s3(c, host, port)
	default:
		s.account(c, host, port)
	}
}

func (s Site) needsHost() bool {
	return slices.Contains([]Kind{SFTP, FTP, FTPES, FTPS, SMB, WebDAV, WebDAVPlain, S3, S3Plain}, s.Kind)
}

// port returns the port if it is not the usual one.
func (s Site) port() (port string, ok bool) {
	port = strings.TrimSpace(s.Port)
	if port == "" || port == "0" || port == "-1" {
		return "", true
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if port = strconv.FormatUint(number, 10); err != nil || port == usualPorts[s.Kind] {
		port = ""
	}
	return port, err == nil
}

func (s Site) host(notes []found.Note) (string, []found.Note, error) {
	host, more, err := address.Host(s.Host)
	for _, n := range more {
		notes = append(notes, found.Note{Code: n.Code, Field: n.Field, Message: n.Message})
	}
	return host, notes, err
}

// server is for what has a server, a user and a password.
func (s Site) server(c *found.Connection, host, port string) {
	c.Options["host"] = host
	set(c, "port", port)
	user := s.User
	switch s.Kind {
	case SFTP:
		c.Type = "sftp"
	case FTP, FTPES:
		c.Type, c.Options["explicit_tls"] = "ftp", "true"
		if s.Kind == FTP {
			c.Notes = append(c.Notes, found.Note{Code: found.Encrypted, Field: "explicit_tls",
				Message: cmp.Or(s.Program, "The other program") + " does not insist on encryption there. filebridge does: if the server cannot do that, the connection will not work."})
		}
	case FTPS:
		c.Type, c.Options["tls"] = "ftp", "true"
		if port == "" {
			c.Options["port"] = "990"
		}
	case SMB:
		c.Type = "smb"
		for _, mark := range []string{`\`, ";"} {
			if domain, name, ok := strings.Cut(user, mark); ok {
				set(c, "domain", domain)
				user = name
				break
			}
		}
	}
	if s.Anonymous && c.Type == "ftp" {
		// Nobody checks this, but servers want something that looks like the address of a person.
		c.Options["user"] = cmp.Or(user, "anonymous")
		typed(c, "pass", "anonymous@example.com")
		return
	}
	if user == "" { // or rclone would sign in with the name that the user has on this computer
		c.Ask("user", "%s has no user name for it. Enter it here.", cmp.Or(s.Program, "The file"))
	}
	set(c, "user", user)
	if s.Kind == SFTP {
		set(c, "key_file", s.KeyFile)
	}
	s.password(c)
}

// password takes the password over, or asks for it.
func (s Site) password(c *found.Connection) {
	name := s.Kind.secret()
	switch {
	case s.Password != "" && usable(s.Password):
		typed(c, name, s.Password)
	case s.Password != "":
		c.Ask(name, "The password in the file has characters that filebridge cannot use. Enter it here.")
	case s.KeyFile != "" && s.Kind == SFTP: // the key is enough, or else the rules after the reader ask
	default:
		c.Ask(name, "%s", cmp.Or(s.NoPassword, "The file has no password for it. Enter it here."))
	}
}

// typed is for a password as somebody has typed it.
func typed(c *found.Connection, name, value string) {
	if c.Typed == nil {
		c.Typed = map[string]string{}
	}
	c.Typed[name] = value
}

func set(c *found.Connection, name, value string) {
	if value != "" {
		c.Options[name] = value
	}
}

func usable(password string) bool {
	return utf8.ValidString(password) && !strings.ContainsFunc(password, unicode.IsControl)
}

// fromHome is for servers where a path begins at the top, or in the home folder of the user.
func (s Site) fromHome(c *found.Connection) {
	folder := s.Path
	switch {
	case folder == "":
		return
	case folder == "~" || strings.HasPrefix(folder, "~/"):
		folder = folder[1:]
	case strings.HasPrefix(folder, "/"):
		c.Root = "/"
	}
	c.Start = s.folder(c, folder)
}

// folder returns a path without slashes at its ends and without empty names. One with .. in it does not come: behind a link, that is
// another folder than people expect.
func (s Site) folder(c *found.Connection, folder string) string {
	var names []string
	for name := range strings.SplitSeq(folder, "/") {
		switch name {
		case "", ".":
		case "..":
			c.LeaveOut("", "The folder in which it begins is left out, because its path has .. in it.")
			return ""
		default:
			names = append(names, name)
		}
	}
	joined := strings.Join(names, "/")
	if !found.Readable(joined) {
		c.LeaveOut("", "The folder in which it begins is left out, because its name has characters that nobody can read.")
		return ""
	}
	return joined
}

// web is for WebDAV. The whole address is one option, because nobody can see where the service begins.
func (s Site) web(c *found.Connection, host, port string) {
	c.Type = "webdav"
	scheme := "https"
	if s.Kind == WebDAVPlain {
		scheme = "http"
	}
	before := len(c.Notes)
	folder := s.folder(c, s.Path)
	if len(c.Notes) > before { // without its path, the address would lead somewhere else
		c.Notes = c.Notes[:before]
		c.Block(found.BadValue, "url", "The path in its address has .. in it, or characters that nobody can read.")
	}
	c.Options["url"] = webAddress(scheme, host, port, folder)
	c.Start = s.folder(c, s.Below)
	set(c, "vendor", s.Vendor)
	if s.Anonymous || s.User == "" && s.Password == "" { // some servers show everybody the same
		return
	}
	set(c, "user", s.User)
	s.password(c)
}

func webAddress(scheme, host, port, folder string) string {
	if port != "" {
		host += ":" + port
	}
	text := scheme + "://" + strings.ReplaceAll(host, "%", "%25") // in front of the name of a network card
	for name := range strings.SplitSeq(folder, "/") {
		if name != "" {
			text += "/" + strings.ReplaceAll(url.PathEscape(name), "@", "%40") // which could also end a password
		}
	}
	return text
}

// s3Services are those for which rclone has a name of its own, because they need other requests, by the end of their servers.
var s3Services = []struct{ end, provider string }{
	{".r2.cloudflarestorage.com", "Cloudflare"},
	{".digitaloceanspaces.com", "DigitalOcean"},
	{".wasabisys.com", "Wasabi"},
	{"storage.googleapis.com", "GCS"},
}

// s3 takes the bucket as the root, because many keys can open only one, and a list of all of them would be refused.
func (s Site) s3(c *found.Connection, host, port string) {
	c.Type = "s3"
	bucket, region, isAmazon := amazon(host)
	if region = cmp.Or(s.Region, region); isAmazon && s.Kind == S3 && port == "" {
		c.Options["provider"] = "AWS"
		if strings.Contains(host, "s3-accelerate.") {
			c.Options["use_accelerate_endpoint"] = "true"
		}
	} else {
		c.Options["provider"], bucket = "Other", ""
		for _, one := range s3Services {
			if strings.HasSuffix("."+host, one.end) || host == one.end {
				c.Options["provider"] = one.provider
			}
		}
		scheme := "https"
		if s.Kind == S3Plain {
			scheme = "http"
		}
		c.Options["endpoint"] = webAddress(scheme, host, port, "")
		if s.PathStyle {
			c.Options["force_path_style"] = "true"
		}
	}
	set(c, "region", region)
	s.inBucket(c, bucket)
	if s.Anonymous {
		return // rclone asks without a signature then
	}
	if s.User == "" {
		c.Ask("access_key_id", "%s has no access key for it. Enter it here.", cmp.Or(s.Program, "The file"))
	}
	set(c, "access_key_id", s.User)
	s.password(c)
}

// ofAmazon is the name of a region.
var ofAmazon = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)

// amazon takes the name of a server at Amazon apart, such as s3.eu-west-1.amazonaws.com or photos.s3.amazonaws.com. ok is false for one that is not
// what rclone uses for a region by itself, such as that of a private network: the connection has to lead to exactly this one.
func amazon(host string) (bucket, region string, ok bool) {
	rest, ok := strings.CutSuffix(host, ".amazonaws.com")
	if !ok {
		if rest, ok = strings.CutSuffix(host, ".amazonaws.com.cn"); !ok {
			return "", "", false
		}
	}
	parts := strings.Split(rest, ".")
	at := slices.IndexFunc(parts, func(part string) bool { return part == "s3" || strings.HasPrefix(part, "s3-") })
	if at < 0 {
		return "", "", false
	}
	after := append([]string{strings.TrimPrefix(strings.TrimPrefix(parts[at], "s3"), "-")}, parts[at+1:]...)
	for _, part := range after {
		switch {
		case part == "" || part == "dualstack" || part == "external-1" || part == "accelerate":
		case ofAmazon.MatchString(part):
			region = part
		default:
			ok = false
		}
	}
	return strings.Join(parts[:at], "."), region, ok
}

// inBucket is for services with buckets: the first name of the path is one.
func (s Site) inBucket(c *found.Connection, bucket string) {
	folder := strings.Trim(s.Path, "/")
	if strings.Contains(folder, "//") { // empty names count there
		folder, _, _ = strings.Cut(folder, "/")
		c.LeaveOut("", "The folder in which it begins is left out, because its path has an empty name in it. It begins at the bucket.")
	}
	folder = s.folder(c, folder)
	if c.Root = bucket; bucket == "" {
		c.Root, folder, _ = strings.Cut(folder, "/")
	}
	c.Start = folder
}

// account is for services where a name and a key open the account, and Google's store.
func (s Site) account(c *found.Connection, host, port string) {
	usual := ""
	switch s.Kind {
	case B2:
		c.Type, usual = "b2", "api.backblazeb2.com"
	case AzureBlob:
		c.Type, usual = "azureblob", s.User+".blob.core.windows.net"
	case AzureFiles:
		c.Type, usual = "azurefiles", s.User+".file.core.windows.net"
	case GoogleStorage:
		c.Type = "google cloud storage"
		if s.User != "" && !strings.Contains(s.User, "@") {
			c.Options["project_number"] = s.User
		} else {
			s.whose(c)
		}
		s.inBucket(c, "")
		return
	default:
		c.Block(found.Unknown, "", "filebridge does not have this kind of server.")
		return
	}
	isUsual := strings.EqualFold(host, usual) || strings.EqualFold("."+host, strings.TrimPrefix(usual, s.User))
	if host != "" && (!isUsual || port != "") {
		c.Options["endpoint"] = webAddress("https", host, port, "")
	}
	if s.User == "" {
		c.Ask("account", "%s has no account for it. Enter it here.", cmp.Or(s.Program, "The file"))
	}
	set(c, "account", s.User)
	s.password(c)
	s.inBucket(c, "")
	if s.Kind == AzureFiles { // where the share is an option
		if c.Root == "" {
			c.Ask("share_name", "%s begins at the list of all shares, and filebridge needs the name of one. Enter it here.", cmp.Or(s.Program, "The other program"))
		}
		set(c, "share_name", c.Root)
		c.Root = ""
	}
}

// tops are the first names of a path that the programs show and that are no folders for rclone.
var tops = map[Kind][]string{GoogleDrive: {"My Drive"}, OneDrive: {"My Files"}}

// service is for services where people sign in with a browser.
func (s Site) service(c *found.Connection) {
	c.Type = map[Kind]string{GoogleDrive: "drive", OneDrive: "onedrive", Dropbox: "dropbox", Box: "box"}[s.Kind]
	s.whose(c)
	folder := s.folder(c, s.Path)
	first, rest, _ := strings.Cut(folder, "/")
	switch {
	case folder == "" || tops[s.Kind] == nil:
		c.Start = folder
	case slices.Contains(tops[s.Kind], first):
		c.Start = rest
	default:
		c.LeaveOut("", "The folder in which it begins is left out: “%s” is at a place that filebridge shows in another way.", found.Shown(folder))
	}
}

// whose says which account to use for the sign-in. Nobody else knows it afterwards.
func (s Site) whose(c *found.Connection) {
	if s.User != "" {
		c.Notes = append(c.Notes, found.Note{Code: found.Account, Message: "In " + cmp.Or(s.Program, "the other program") + ", it belongs to the account " + found.Shown(s.User) + ". Use the same one when you sign in."})
	}
}
