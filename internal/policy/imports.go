package policy

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Import says what happens to an option when a connection is taken over from the settings of another
// program.
type Import string

// What can happen to an option in an import.
const (
	Keep Import = "keep"
	// LeaveOut is for options without which the connection leads to the same place and is as safe as
	// any other, or does not work and says why.
	LeaveOut Import = "leave_out"
	// Block is for options without which it would be another connection.
	Block Import = "block"
)

// ImportOption returns what an import does with an option of the class. Whether the connection is
// encrypted is another question, see CheckTransport.
func ImportOption(class Class, provider, name, value string) Import {
	switch class {
	case Reference:
		return Block
	case Managed, Denied, Through: // no other program knows our connections
		return LeaveOut
	case Exec:
		if !harmless(name, value) {
			return Block
		}
	case Weakens:
		if !harmless(name, value) {
			return LeaveOut
		}
	}
	if RunsOnServer(provider, name) && !usualCommand(name, value) || MakesPublic(provider, name, value) {
		return LeaveOut
	}
	return Keep
}

// AsksAboutCertificate reports whether the user can accept a certificate that this computer does not trust, for one connection of a provider. A
// test in internal/rcl compares this with what the engine does.
func AsksAboutCertificate(provider string) bool {
	return slices.Contains([]string{"ftp", "http", "s3", "swift", "webdav"}, provider)
}

// RunsOnServer reports whether an option is a command for the server. It runs there with everything
// that the account may do, so a file from a stranger could do anything on the user's own server.
func RunsOnServer(provider, name string) bool {
	return provider == "sftp" && (name == "server_command" || strings.HasSuffix(name, "sum_command"))
}

// usualCommand reports whether rclone itself could have written the command, after it has found out
// what the server has. It writes some of them into the option of another checksum.
func usualCommand(name, value string) bool {
	return value == "" || name != "server_command" && slices.Contains(sumCommands, value)
}

// sumCommands are the commands that rclone 1.76.1 tries by itself (backend/sftp/sftp.go:2154).
var sumCommands = []string{
	"none", // the server has nothing that fits
	"md5sum", "md5 -r", "rclone md5sum",
	"sha1sum", "sha1 -r", "rclone sha1sum",
	"crc32", "rclone hashsum crc32",
	"sha256sum", "sha256 -r", "rclone hashsum sha256",
	"b3sum", "rclone hashsum blake3",
	"rclone hashsum xxh3",
	"xxh128sum", "xxhsum -H2", "rclone hashsum xxh128",
	powerShellSum("md5"), powerShellSum("sha1"), powerShellSum("sha256"),
}

func powerShellSum(checksum string) string {
	return fmt.Sprintf(`&{param($Path);Get-FileHash -Algorithm %s -LiteralPath $Path -ErrorAction Stop|Select-Object -First 1 -ExpandProperty Hash|ForEach-Object{"$($_.ToLower())  ${Path}"}}`, checksum)
}

// OneHolder reports whether only one program can have a sign-in at this provider. Box accepts a
// refresh token only once (docs/content/box.md of rclone), and Jottacloud ends the sign-in of both
// programs if one of them uses an old one (docs/content/jottacloud.md).
func OneHolder(provider string) bool { return provider == "box" || provider == "jottacloud" }

// MicrosoftSignIn are the servers on which people sign in to OneDrive, as rclone has them.
var MicrosoftSignIn = []string{"login.microsoftonline.com", "login.microsoftonline.us", "login.microsoftonline.de", "login.chinacloudapi.cn"}

// IsUsualSignIn reports whether an address for the sign-in is one of the service itself, although it is not the default of the
// option. The guide of rclone tells everybody who has an app for one organisation to name that in the path at Microsoft. What
// stands behind a question mark could name the program of somebody else.
func IsUsualSignIn(provider, address string) bool {
	if provider == "jottacloud" {
		return address == JottacloudSignIn
	}
	u, err := url.Parse(address)
	return provider == "onedrive" && err == nil && u.Scheme == "https" && u.User == nil && !strings.ContainsAny(address, "?#") &&
		slices.Contains(MicrosoftSignIn, strings.ToLower(u.Host))
}

// SameServer reports whether two values of an option that names a server mean the same address. The case of letters does not
// count in the name of the server, and neither does a slash at the end.
func SameServer(one, other string) bool {
	return one == other || strings.EqualFold(strings.TrimSuffix(one, "/"), strings.TrimSuffix(other, "/")) && tidied(one) == tidied(other)
}

func tidied(address string) string {
	if !strings.Contains(address, "://") {
		address = "//" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	u.Host, u.Path = strings.ToLower(u.Host), strings.TrimSuffix(u.Path, "/")
	return u.String()
}

// placeNames are options, beside those that TellsApart and NamesServer know, without which a connection would lead to another
// place or sign in as somebody else.
var placeNames = map[string][]string{
	anyProvider: {
		"port", "region", "zone", "protocol", // of the server
		"app_folder", "device", "doi", "library", "mountid", "mountpoint", "namespace", "root_namespace", "root_prefix", "service",
		"share_name", "shared_files", "shared_folder", "shared_folders", "shared_with_me", "starred_only", "trashed_only", "workspace_id",
		"anonymous", "application_credential_id", "application_credential_name", "box_sub_type", "client_credentials", "client_id", "compartment", "config_profile",
		"domain", "env_auth", "ibm_resource_instance_id", "msi_client_id", "msi_mi_res_id", "msi_object_id", "public_key", "role_arn",
		"tenant", "tenant_domain", "tenant_id", "use_emulator", "use_msi", "user_id",
	},
	// A union is not here: with another search_policy it shows the same names, and of several files with one name another one counts.
	"chunker":             {"meta_format", "name_format", "start_from", "transactions"}, // with others, other files count as parts of one
	"compress":            {"mode"},                                                     // it is the ending of the files
	"crypt":               {"directory_name_encryption", "filename_encoding", "filename_encryption", "no_data_encryption", "suffix"},
	"koofr":               {"provider"}, // it is the name of the service
	"oracleobjectstorage": {"provider"}, // it is the way to sign in
}

// SaysWhere reports whether an option says where a connection leads or who signs in. Two connections that differ only in others
// are the same with other settings. class is the one of the option.
func SaysWhere(class Class, provider, name string) bool {
	return class == File || NamesServer(class, provider, name) || TellsApart(name) ||
		slices.Contains(placeNames[anyProvider], name) || slices.Contains(placeNames[provider], name)
}

// TellsApart reports whether an option tells two accounts at one service apart, or two places in one account. Those that name
// a server do that too, see NamesServer.
func TellsApart(name string) bool {
	return slices.Contains([]string{"user", "username", "email", "apple_id", "account", "account_id", "cloud_name", "project_number",
		"impersonate", "team_drive", "drive_id", "root_folder_id", "root_folder_slug"}, name)
}

// NamesUser reports whether an option is the name of a person or an account, with which somebody signs in.
func NamesUser(name string) bool {
	return slices.Contains([]string{"user", "username", "email", "apple_id", "account", "account_id", "impersonate", "impersonate_admin", "user_id",
		"owned_by", "application_credential_name", "application_credential_id"}, name)
}

// CanHaveSecret reports whether an option that is no secret can still have one in it: the variables for the commands at a server are any text.
func CanHaveSecret(name string) bool { return name == "set_env" }
