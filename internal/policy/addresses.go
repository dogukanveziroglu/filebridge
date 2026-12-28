package policy

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// serverNames are options that name a server without being a whole address.
var serverNames = map[string][]string{
	"hdfs":   {"namenode"},
	"pcloud": {"hostname"},
	"storj":  {"satellite_address"},
	"zoho":   {"region"}, // it becomes a part of the names of all servers
}

// NamesServer reports whether an option names a server or a proxy that gets requests of the connection, and with them its
// password, its key or its sign-in. Whoever takes settings over from somebody else has to see it. class is the one of the
// option.
func NamesServer(class Class, provider, name string) bool {
	return class == URL || name == "host" || slices.Contains(serverNames[provider], name)
}

// hostParts are plain options that a backend, or its library, puts into the middle of the name of a server.
var hostParts = map[string]string{
	"azureblob":           "account",
	"azurefiles":          "account",
	"oracleobjectstorage": "region",
	"qingstor":            "zone",
	"s3":                  "region",
	"zoho":                "region",
}

// notInPath are the characters that end a part of a path or the path itself, or that stand for one that does.
const notInPath = `/\#?% `

// pathParts are plain options that a backend puts into the path of an address, with the characters that they cannot have
// there. It is the address of the page where people sign in, of the server that gives out the token, or of the files. This
// covers every provider with a sign-in in the browser: of those that are not here, such as Dropbox and Google, rclone escapes
// everything.
var pathParts = map[string]map[string]string{
	"box":         {"root_folder_id": notInPath},
	"huaweidrive": {"root_folder_id": notInPath},
	"jottacloud":  {"device": "/", "mountpoint": "/"}, // rclone escapes all but these
	"kdrive":      {"drive_id": notInPath},
	"onedrive": {
		"tenant":             notInPath,
		"tenant_api_version": notInPath,
		"drive_id":           notInPath,
		"root_folder_id":     `/\?% `, // rclone takes a # out, which stands between a drive and a folder in it
	},
	"sharefile": {"root_folder_id": notInPath},
	"zoho":      {"root_folder_id": notInPath},
}

// regions are the only values of the option region with which rclone finds a server of the service. The names of all servers of
// Zoho end with it, and any other one can be a server of somebody else, who would get the password, the sign-in and the files.
var regions = map[string][]string{
	"onedrive": {"global", "us", "de", "cn"},
	"zoho":     {"com", "eu", "in", "jp", "com.cn", "com.au"},
}

// ownServers are options in which rclone keeps a server or an address that the service has named after a sign-in. It believes
// everything that stands there, and sends the sign-in to it.
var ownServers = map[string]struct {
	options []string
	form    *regexp.Regexp
	says    string
}{
	"pcloud": {[]string{"hostname"}, regexp.MustCompile(`(?i)^([a-z0-9-]+\.)+pcloud\.com$`), "the name of a server of pcloud.com"},
	"sugarsync": {[]string{"user", "root_id", "deleted_id"}, regexp.MustCompile(`(?i)^https://([a-z0-9-]+\.)*sugarsync\.com/[^?#\\\s]*$`),
		"an address at sugarsync.com, which comes from the sign-in"},
}

// checkParts refuses an option that would make another address of the one that people expect. In the name of a server, it could
// end the name too early. In a path, it could bring in the client id of somebody else and the server that gets the answer of the
// sign-in, and nobody would see that.
func checkParts(provider string, options map[string]string) error {
	if name := hostParts[provider]; name != "" {
		bad := `/\#?@:% `
		if provider == "oracleobjectstorage" {
			bad = "." + bad // its library takes a region with a dot for the whole rest of the name
		}
		if err := checkPart(name, options[name], "the name of the server", bad); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(pathParts[provider])) {
		if err := checkPart(name, options[name], "an address", pathParts[provider][name]); err != nil {
			return err
		}
	}
	if known, region := regions[provider], options["region"]; known != nil && region != "" && !slices.Contains(known, region) {
		return wire.Errorf(wire.CodeOptionInvalid, "the region must be one of %s", strings.Join(known, ", ")).WithField("region")
	}
	own := ownServers[provider]
	for _, name := range own.options {
		if options[name] != "" && !own.form.MatchString(options[name]) {
			return wire.Errorf(wire.CodeOptionInvalid, "%s must be %s", name, own.says).WithField(name)
		}
	}
	return nil
}

// checkPart refuses a value that becomes a part of something, if it has one of the bad characters or leads upwards. A space
// among them stands for every kind of space.
func checkPart(name, value, of, bad string) error {
	signs, noSpaces := strings.CutSuffix(bad, " ")
	switch {
	case strings.Trim(value, ".") == "" && value != "":
		return wire.Errorf(wire.CodeOptionInvalid, "%s becomes a part of %s, so it cannot be %s", name, of, value).WithField(name)
	case strings.ContainsAny(value, signs), strings.ContainsFunc(value, unicode.IsControl), noSpaces && strings.ContainsFunc(value, unicode.IsSpace):
		text := strings.Join(strings.Split(signs, ""), " ")
		if noSpaces {
			text += " or a space"
		}
		return wire.Errorf(wire.CodeOptionInvalid, "%s becomes a part of %s, so it cannot contain %s", name, of, text).WithField(name)
	}
	return nil
}
