// Package cyberduck reads the bookmarks of Cyberduck and Mountain Duck. Each one is a file of its own that ends with .duck: a property
// list of Apple with one dictionary. It writes nothing and reads no other file. The passwords are never in there: both programs keep them
// in the key store of the system, and filebridge does not look into it.
package cyberduck

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/site"
	"github.com/dogukanveziroglu/filebridge/internal/imports/xmltree"
)

const (
	name = "Cyberduck"
	// maxSize is the size of the largest bookmark in bytes. Usual ones have less than 4,000.
	maxSize     = 64 << 10
	maxWarnings = 20
)

// File is one bookmark.
type File struct {
	Name string // for messages, "" if nobody knows it
	Data []byte
}

// Is reports whether a file is a bookmark.
func Is(data []byte) bool {
	return bytes.Contains(data[:min(len(data), 4096)], []byte("<plist")) && bytes.Contains(data, []byte("<key>Protocol</key>")) || isBinary(data)
}

// isBinary is for the form in which very old versions wrote a property list.
func isBinary(data []byte) bool { return bytes.HasPrefix(data, []byte("bplist")) }

// kinds are the kinds of servers that filebridge has too, by the names of Cyberduck for them.
var kinds = map[string]site.Kind{
	"ftp": site.FTP, "ftps": site.FTPES, "sftp": site.SFTP, "dav": site.WebDAVPlain, "davs": site.WebDAV,
	"s3": site.S3, "s3-login": site.S3, "s3-iam": site.S3, "b2": site.B2, "azure": site.AzureBlob, "smb": site.SMB,
	"gs": site.GoogleStorage, "googlestorage": site.GoogleStorage, "googledrive": site.GoogleDrive,
	"onedrive": site.OneDrive, "sharepoint": site.OneDrive, "sharepoint-site": site.OneDrive,
	"dropbox": site.Dropbox, "box": site.Box,
	"nextcloud": site.WebDAV, "owncloud": site.WebDAV,
}

// others are those of which a bookmark does not say what filebridge needs.
var others = map[string]string{
	"azure-oauth": "Azure with a sign-in in the browser", "brick": "Files.com", "freenet": "the WebDAV server of freenet", "swift": "OpenStack Swift",
}

// Read returns the bookmarks in the order of the files. A broken one costs only itself, but isAlone makes it an error, because somebody has
// chosen this one file.
func Read(files []File, isAlone bool) (all []found.Connection, warnings []string, err error) {
	keys, bad, more := found.Keys{}, 0, 0
	for _, f := range files {
		c, why := bookmark(f.Data, keys)
		switch {
		case why != "" && isAlone:
			if isBinary(f.Data) {
				return nil, []string{why}, nil
			}
			return nil, nil, found.ErrInvalid
		case why != "":
			if bad++; bad <= maxWarnings {
				warnings = append(warnings, fmt.Sprintf("The bookmark %s was left out: %s", found.Shown(f.Name), why))
			}
		case len(all) == found.MaxConnections:
			more++
		default:
			all = append(all, c)
		}
	}
	if bad > maxWarnings {
		warnings = append(warnings, fmt.Sprintf("%d more bookmarks were left out for reasons like these.", bad-maxWarnings))
	}
	if more > 0 {
		warnings = append(warnings, fmt.Sprintf("There are %d bookmarks. Only the first %d are here.", found.MaxConnections+more, found.MaxConnections))
	}
	return all, warnings, nil
}

func bookmark(data []byte, keys found.Keys) (c found.Connection, why string) {
	switch {
	case len(data) > maxSize:
		return c, "it is too large for a bookmark."
	case isBinary(data):
		return c, "it is in the binary form of a very old version. Open it in Cyberduck, change something in it and save it, or enter it here by hand."
	}
	file, err := xmltree.Parse(data)
	if err != nil {
		return c, "it is damaged."
	}
	d := dictionary(file)
	if d == nil || d.text("Protocol") == "" {
		return c, "it is no bookmark."
	}
	return d.connection(keys), ""
}

// dict is a dictionary of a property list.
type dict map[string]*xmltree.Node

// dictionary returns the outermost dictionary of a property list, or nil.
func dictionary(file *xmltree.Node) dict {
	if file.Name != "plist" {
		return nil
	}
	return dictOf(file.Child("dict"))
}

func dictOf(n *xmltree.Node) dict {
	if n == nil || n.Name != "dict" {
		return nil
	}
	d := dict{}
	key := ""
	for _, child := range n.Children {
		if child.Name == "key" {
			key = strings.TrimSpace(child.Text)
		} else if key != "" {
			if d[key] == nil { // nobody can tell which of two would count, and all readers have to say the same
				d[key] = child
			}
			key = ""
		}
	}
	return d
}

// text returns a value that is a text or a number.
func (d dict) text(key string) string {
	if n := d[key]; n != nil && (n.Name == "string" || n.Name == "integer") {
		return strings.TrimSpace(n.Text)
	}
	return ""
}

func (d dict) isOn(key string) bool {
	return d[key] != nil && d[key].Name == "true" || strings.EqualFold(d.text(key), "true") || d.text(key) == "1"
}

// path returns the path of a file. Newer versions write a dictionary, which also has what macOS needs to open the file.
func (d dict) path(key string) string {
	if path := d.text(key); path != "" {
		return path
	}
	return cmp.Or(dictOf(d[key]).text("Path"), dictOf(d[key+" Dictionary"]).text("Path"))
}

func (d dict) connection(keys found.Keys) found.Connection {
	c := found.Connection{Name: cmp.Or(d.text("Nickname"), d.text("Hostname"))}
	if n := d["Comment"]; n != nil && n.Name == "string" {
		c.Note = strings.TrimSpace(n.Text)
	}
	if n := d["Labels"]; n != nil && n.Name == "array" {
		for _, label := range n.Children {
			if label.Name == "string" {
				c.Folder = append(c.Folder, strings.TrimSpace(label.Text))
			}
		}
	}
	protocol := strings.ToLower(d.text("Protocol"))
	if c.Name == "" {
		c.Name = protocol
	}
	c.Key = keys.Free(nil, c.Name) // several labels are no path
	kind, known := kinds[protocol]
	switch {
	case protocol == "file":
		c.Block(found.Unknown, "", "It is a folder of this computer, which filebridge has without a connection.")
		return c
	case others[protocol] != "":
		c.Block(found.Unknown, "", "It is for %s, and the bookmark does not say all that filebridge needs for that. Add it as a new connection.", others[protocol])
		return c
	case !known:
		c.Block(found.Unknown, "", "filebridge does not have this kind of server (%s in Cyberduck).", found.Shown(protocol))
		return c
	}
	user := d.text("Username")
	s := site.Site{
		Kind: kind, Host: d.text("Hostname"), Port: d.text("Port"), User: user, Program: name,
		Anonymous: user == "anonymous", KeyFile: d.path("Private Key File"), Region: d.text("Region"), Path: d.text("Path"),
		NoPassword: "Cyberduck and Mountain Duck keep it in the key store of the system, where filebridge does not look. Enter it here.",
	}
	switch {
	case protocol == "s3-login" || protocol == "s3-iam":
		s.User, s.Anonymous = "", false
		s.NoPassword = "Cyberduck gets it from a sign-in at Amazon each time. Enter the one of an access key here."
	case kind == site.FTPES && s.Port == "990":
		s.Kind = site.FTPS // where the encryption begins at once
	case protocol == "nextcloud" || protocol == "owncloud":
		d.cloud(&s, protocol, &c)
	case protocol == "sharepoint" || protocol == "sharepoint-site":
		c.Notes = append(c.Notes, found.Note{Code: found.Account, Message: "It is for SharePoint. Choose its site when you sign in."})
	}
	if s.Vendor != "" {
		s.Below, s.Path = splitCloud(s.Path)
	}
	s.Into(&c)
	c.DownloadTo = d.path("Download Folder")
	d.leaveOut(kind, &c)
	return c
}

const dav = "/remote.php/"

// cloud gives a bookmark of Nextcloud or ownCloud the whole address of its files, which Cyberduck finds out by itself.
func (d dict) cloud(s *site.Site, protocol string, c *found.Connection) {
	s.Vendor = protocol
	if at := strings.Index(s.Path, dav); at >= 0 { // the bookmark has it
		return
	}
	if s.User == "" {
		c.Block(found.BadValue, "user", "It has no user name, and the address of the files at %s has it in it. Add it as a new connection.", d.text("Hostname"))
		return
	}
	s.Path = dav + "dav/files/" + s.User + "/" + strings.Trim(s.Path, "/")
}

// splitCloud cuts what stands behind the address of the files off, because that is where the connection begins.
func splitCloud(path string) (start, address string) {
	at := strings.Index(path, dav)
	if at < 0 {
		return "", path
	}
	parts := strings.Split(strings.Trim(path[at+len(dav):], "/"), "/")
	most := 1 // remote.php/webdav
	if parts[0] == "dav" {
		most = 3 // remote.php/dav/files/anna
	}
	most = min(most, len(parts))
	return strings.Join(parts[most:], "/"), path[:at] + dav + strings.Join(parts[:most], "/")
}

// leaveOut names what is in a bookmark and does something that filebridge does not have.
func (d dict) leaveOut(kind site.Kind, c *found.Connection) {
	if d.isOn("Readonly") || d.isOn("Read Only") {
		c.Notes = append(c.Notes, found.Note{Code: found.Closed,
			Message: "The other program only reads there. filebridge has no such setting, so it can also change and delete files there."})
	}
	isFTP := slices.Contains([]site.Kind{site.FTP, site.FTPES, site.FTPS}, kind)
	if mode := strings.ToLower(d.text("FTP Connect Mode")); isFTP && (mode == "active" || mode == "port") {
		c.LeaveOut("", "Active mode is left out: filebridge opens every connection itself, as almost all servers want it.")
	}
	if encoding := d.text("Encoding"); encoding != "" && !strings.EqualFold(encoding, "UTF-8") {
		c.LeaveOut("", "The letters %s are left out: filebridge takes all names for UTF-8.", found.Shown(encoding))
	}
	if d.text("Client Certificate") != "" {
		c.LeaveOut("", "The certificate with which Cyberduck shows who you are is left out. If the server wants it, the connection will not work.")
	}
	if zone := d.text("Timezone"); zone != "" && isFTP {
		c.LeaveOut("", "The time zone %s is left out.", found.Shown(zone))
	}
	if custom := dictOf(d["Custom"]); len(custom) > 0 {
		c.LeaveOut("", "Settings of its own are left out (%d).", len(custom))
	}
	// A profile of a service can be more than its server. What the bookmark says itself was taken.
	provider := d.text("Provider")
	if kind == site.S3 && provider != "" && c.Options["provider"] == "Other" {
		c.Notes = append(c.Notes, found.Note{Code: found.NotDecided,
			Message: "In Cyberduck, it belongs to the connection profile " + found.Shown(provider) + ". filebridge has only what stands in the bookmark, so check the connection once it is there."})
	}
}
