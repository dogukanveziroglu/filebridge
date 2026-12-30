package address

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// server is where the options of a connection lead.
type server struct {
	protocol   string // "https" or "http" for what has a web address, otherwise ""
	host, port string // without a host, it is S3 at Amazon
	user       string
	domain     string   // of SMB
	base       []string // the folder that the options name themselves
}

// serverOf reads the options that say where a connection leads. ok is false if no address could say that.
func serverOf(typ string, options map[string]string) (s server, ok bool) {
	switch typ {
	case sftp, ftp, smb:
		s = server{host: options["host"], port: cmp.Or(options["port"], usualPorts[typ]), user: options["user"], domain: options["domain"]}
		if strings.Count(s.host, ":") > 1 && !strings.HasPrefix(s.host, "[") {
			s.host = "[" + s.host + "]"
		}
	case webdav, web, s3:
		text := options["url"]
		if typ == s3 {
			if text = options["endpoint"]; text == "" {
				return s, options["provider"] == "AWS" || options["provider"] == ""
			}
		}
		if !strings.Contains(text, "://") {
			text = "https://" + text
		}
		u, err := url.Parse(text)
		if err != nil || strings.ContainsAny(text, "?#") || strings.Contains(strings.ToUpper(u.EscapedPath()), "%2F") || typ == s3 && strings.Trim(u.Path, "/") != "" {
			return s, false
		}
		s = server{protocol: u.Scheme, host: u.Host, port: cmp.Or(u.Port(), usualPorts[u.Scheme]), base: names(typ, u.Path)}
		s.host = strings.TrimSuffix(u.Host, ":"+u.Port())
		if typ != s3 {
			s.user = cmp.Or(options["user"], u.User.Username())
		}
	}
	s.host, ok = cleanHost(s.host)
	return s, ok
}

// hasHome reports whether a path without a slash in front begins in the home folder of the user.
func hasHome(typ string) bool { return typ == sftp || typ == ftp }

// names returns the names in a path. Two slashes in a row are like one for programs that open files, but not for S3 and the web.
func names(typ, folder string) []string {
	all := strings.Split(strings.TrimSuffix(strings.TrimPrefix(folder, "/"), "/"), "/")
	return slices.DeleteFunc(all, func(name string) bool {
		return name == "" && (len(all) == 1 || typ == sftp || typ == ftp || typ == smb)
	})
}

// Fit is how a saved connection fits a place.
type Fit struct {
	Server bool   // it is the same server, and the same user if the address names one, so that another root would be enough
	Inside bool   // the place is in the root of the connection too
	Path   string // relative to that root
	Depth  int    // how many folders the root is below the top
	// Account tells those apart who see other files at the same path, because each has a part of the server, and the servers that have the
	// same name on another way. A key id can be in it, so it stays in the engine.
	Account string
}

// Fit compares a place with a saved connection. Options have the defaults of the provider for what nobody has set.
func (p Place) Fit(typ, root string, options map[string]string) (f Fit) {
	if !slices.Contains(p.Types, typ) {
		return f
	}
	want, ok := serverOf(typ, p.Options)
	has, isRight := serverOf(typ, options)
	if !ok || !isRight || want.host != has.host || want.port != has.port {
		return f
	}
	if typ != s3 && want.protocol != has.protocol {
		return f // at a port that both name. An address of S3 cannot say that a server has no encryption
	}
	if has.host == "" && !isUsualRegion(options["region"]) {
		return f // another bucket can have the name there
	}
	has.domain = cmp.Or(has.domain, usualDomain)
	sameWord := func(one, other string) bool { return one == other || typ == smb && strings.EqualFold(one, other) }
	if want.user != "" && !sameWord(want.user, has.user) || want.domain != "" && !sameWord(want.domain, has.domain) {
		return f
	}
	above, whole := slices.Concat(has.base, names(typ, root)), slices.Concat(want.base, names(typ, p.Root), names(typ, p.Path))
	begins := func(with []string) bool {
		for i, name := range with {
			if i == len(whole) || whole[i] != name && (typ != smb || i > 0 || !strings.EqualFold(whole[i], name)) { // the case of a share does not count
				return false
			}
		}
		return true
	}
	f.Server = begins(has.base) // or no other root would help
	// Nobody knows where the home folder is before the server was asked.
	if hasHome(typ) && p.FromHome == strings.HasPrefix(root, "/") || !begins(above) {
		return f
	}
	f.Inside, f.Path, f.Depth = true, strings.Join(whole[len(above):], "/"), len(above)
	f.Account = strings.Join([]string{has.domain, has.user, options["access_key_id"], options["jump"], options["socks_proxy"], options["http_proxy"]}, "\n")
	return f
}

// Write returns the address of the folder start in a connection, without a password. It is false if no address can say all of it, or if
// reading it would lead somewhere else.
func Write(typ, root, start string, options map[string]string) (string, bool) {
	s, ok := serverOf(typ, options)
	if !ok || options["jump"] != "" || options["socks_proxy"] != "" || options["http_proxy"] != "" {
		return "", false // over another server, the same name can be another one
	}
	name, usual := typ, cmp.Or(usualPorts[s.protocol], usualPorts[typ])
	switch typ {
	case ftp:
		tls, later := isOn(options["tls"]), isOn(options["explicit_tls"])
		if tls != (s.port == implicitTLS) || !tls && !later {
			return "", false
		}
		if name = "ftpes"; tls {
			name = "ftps"
		}
	case webdav:
		name = map[string]string{"https": "davs", "http": "dav"}[s.protocol]
	case web:
		name = s.protocol
	case s3:
		usual = "" // only the port says that it is a server
		if s.host == "" && !isUsualRegion(options["region"]) || s.protocol == "http" {
			return "", false
		}
	}
	login := written(s.user)
	if s.domain != "" && !strings.EqualFold(s.domain, usualDomain) {
		login = written(s.domain) + ";" + login
	}
	if login != "" {
		login += "@"
	}
	port := ""
	if s.port != usual {
		port = ":" + s.port
	}
	folders := slices.Concat(s.base, names(typ, root), names(typ, start))
	for i, folder := range folders {
		folders[i] = written(folder)
	}
	if hasHome(typ) && !strings.HasPrefix(root, "/") {
		folders = slices.Insert(folders, 0, "~")
	} else if hasHome(typ) && len(folders) > 0 && folders[0] == "~" {
		folders[0] = "%7E"
	}
	host := strings.ReplaceAll(s.host, "%", "%25") // in front of the name of a network card
	text := name + "://" + login + host + port + "/" + strings.Join(folders, "/")
	if s.host == "" {
		text = name + "://" + strings.Join(folders, "/")
	}
	// Whatever this has not thought of must not lead people to another place.
	p, err := Read(text)
	if err != nil || len(p.LeftOut) > 0 {
		return "", false
	}
	fit := p.Fit(typ, root, options)
	return text, fit.Inside && fit.Path == strings.Join(names(typ, start), "/")
}

// usualDomain is the one of SMB that rclone takes if nobody names one.
const usualDomain = "WORKGROUP"

func isOn(value string) bool {
	on, err := strconv.ParseBool(value)
	return err == nil && on
}

// isUsualRegion reports whether a bucket with this region is in the part of Amazon that everybody can reach. China and the governments
// have parts of their own, with other buckets of the same names.
func isUsualRegion(region string) bool {
	return !strings.HasPrefix(region, "cn-") && !strings.Contains(region, "-gov-") && !strings.Contains(region, "-iso")
}

// written writes a name so that nothing in it can be mistaken for a part of the address.
func written(name string) string {
	return strings.NewReplacer("@", "%40", ":", "%3A").Replace(url.PathEscape(name))
}

// Name is a name for a new connection to a place: that of the server, or of the bucket at Amazon.
func (p Place) Name() string {
	if len(p.Types) == 0 {
		return ""
	}
	if s, _ := serverOf(p.Types[0], p.Options); s.host != "" {
		return strings.Trim(s.host, "[]")
	}
	return p.Root // the bucket
}
