package policy

import (
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// anyProvider holds options that mean the same wherever they appear.
const anyProvider = ""

// classes names every option that needs more than the flags rclone gives it. The
// keys are rclone's provider and option names.
var classes = map[string]map[string]Class{
	anyProvider: {
		// Every provider with an OAuth sign-in. The client secret and the refresh
		// token go to token_url.
		"auth_url":  URL,
		"token_url": URL,
	},

	// Providers that build on another one.
	"alias":    {"remote": Reference},
	"archive":  {"remote": Reference},
	"chunker":  {"remote": Reference},
	"combine":  {"upstreams": Reference},
	"compress": {"remote": Reference},
	"hasher":   {"remote": Reference},
	"union":    {"upstreams": Reference},
	"cache": {
		"remote":        Reference,
		"plex_url":      URL,
		"plex_insecure": Weakens,
		"db_path":       Managed,
		"chunk_path":    Managed,
		// With it, a file can be seen and read back before it is on the server.
		"tmp_upload_path": Managed,
	},
	"crypt": {
		"remote": Reference,
		// Without it a wrong password makes every folder look empty.
		"strict_names": Managed,
		// With the first one, a damaged block of a file is read as zeros, without an error. The second one writes the names into the log, and
		// the third one lets rclone give a file another place without a look at its password.
		"pass_bad_blocks":            Managed,
		"show_mapping":               Managed,
		"server_side_across_configs": Managed,
	},

	"azureblob":  azure,
	"azurefiles": azure,
	"b2":         {"endpoint": URL, "download_url": URL},
	"box":        {"box_config_file": File},
	"cloudinary": {"upload_prefix": URL},
	"doi":        {"doi_resolver_api_url": URL},
	"dosya":      {"api_url": URL},
	"drive":      {"service_account_file": File},
	"filefabric": {"url": URL},
	"filescom":   {"site": URL}, // a name, a domain or a whole address
	"ftp": {
		"no_check_certificate":       Weakens,
		"allow_insecure_tls_ciphers": Weakens,
		"ask_password":               Managed, // reads standard input
		"socks_proxy":                URL,
		"http_proxy":                 URL,
	},
	"google cloud storage": {"service_account_file": File, "endpoint": URL},
	"google photos":        {"proxy": URL}, // the address of a download helper
	"hidrive":              {"endpoint": URL},
	"http":                 {"url": URL},
	"imagekit":             {"endpoint": URL},
	"internetarchive":      {"endpoint": URL, "front_endpoint": URL},
	"jottacloud":           {"tokenURL": URL},
	"kdrive":               {"endpoint": URL},
	"koofr":                {"endpoint": URL},
	"onedrive":             {"tenant_url": URL},
	"oracleobjectstorage": {
		"endpoint":              URL,
		"config_file":           File,
		"sse_customer_key_file": File,
	},
	"pixeldrain": {"api_url": URL},
	"qingstor":   {"endpoint": URL},
	"s3": {
		// With env_auth the AWS library runs the credential_process command of the
		// profile in the named file.
		"env_auth":                Exec,
		"profile":                 Exec,
		"shared_credentials_file": Exec,
		"endpoint":                URL,
		"download_url":            URL,
		"sts_endpoint":            URL,
		"ibm_iam_endpoint":        URL,
		// With the first, rclone does not ask what it has stored. With the second, it says that
		// every file exists.
		"no_head":        Managed,
		"no_head_object": Managed,
	},
	"seafile":   {"url": URL},
	"sftp":      sshServer,
	"ssh":       sshServer, // internal/rcl adds this one to those of rclone
	"shade":     {"endpoint": URL},
	"sharefile": {"endpoint": URL},
	"sia":       {"api_url": URL},
	"smb":       {"kerberos_ccache": File},
	"swift":     {"auth": URL, "storage_url": URL},
	"webdav": {
		"url":                  URL,
		"bearer_token_command": Exec,
		"unix_socket":          File,
		// Sends the password to any server the first one points to.
		"auth_redirect": Weakens,
	},
}

var sshServer = map[string]Class{
	"ssh":         Exec,
	"key_file":    File,
	"pubkey_file": File,
	// The lists replace the safe defaults and can name broken algorithms.
	"use_insecure_cipher": Weakens,
	"ciphers":             Weakens,
	"key_exchange":        Weakens,
	"macs":                Weakens,
	"host_keys":           Managed,
	"known_hosts_file":    Managed,
	"pin_host_key":        Managed,
	"host_key_algorithms": Managed,
	"ask_password":        Managed, // reads standard input
	"socks_proxy":         URL,
	"http_proxy":          URL,
	"jump":                Through,
}

var azure = map[string]Class{
	// Both let the Azure library run az, azd and PowerShell.
	"env_auth":                Exec,
	"use_az":                  Exec,
	"client_certificate_path": File,
	"service_principal_file":  File,
	"endpoint":                URL,
	"no_head_object":          Managed, // as for s3; only azureblob has it
}

// bases says on how many folders of other connections one of a type can be built. cache and archive are not among them: rclone gives the
// first one up itself, and the second one is a file with others in it.
var bases = map[string]wire.Bases{
	"alias":    {Least: 1, Most: 1},
	"chunker":  {Least: 1, Most: 1},
	"combine":  {Least: 1, Named: true},
	"compress": {Least: 1, Most: 1},
	"crypt":    {Least: 1, Most: 1},
	Vault:      {Least: 1, Most: 1},
	"hasher":   {Least: 1, Most: 1},
	"union":    {Least: 2}, // rclone opens none with only one folder
}

// switches are the exec and weakens options that are either on or off.
var switches = map[string]bool{
	"allow_insecure_tls_ciphers": true,
	"auth_redirect":              true,
	"env_auth":                   true,
	"no_check_certificate":       true,
	"plex_insecure":              true,
	"use_az":                     true,
	"use_insecure_cipher":        true,
}

// notSecret are options that rclone marks as sensitive although they only name a
// person, a server or a place. People need to see them to tell connections apart.
// Everything else that is sensitive counts as a secret, access key ids included,
// because some S3 services use them as part of the secret.
var notSecret = map[string]bool{
	"account":                     true,
	"account_id":                  true,
	"apple_id":                    true,
	"application_credential_id":   true,
	"application_credential_name": true,
	"client_id":                   true,
	"cloud_name":                  true,
	"compartment":                 true,
	"domain":                      true,
	"drive_id":                    true,
	"email":                       true,
	"host":                        true,
	"impersonate":                 true,
	"impersonate_admin":           true,
	"msi_client_id":               true,
	"msi_mi_res_id":               true,
	"msi_object_id":               true,
	"namenode":                    true,
	"namespace":                   true,
	"project_number":              true,
	"public_key":                  true,
	"root_folder_id":              true,
	"root_folder_slug":            true,
	"service_principal_name":      true,
	"spn":                         true,
	"sse_kms_key_id":              true,
	"team_drive":                  true,
	"tenant":                      true,
	"tenant_domain":               true,
	"tenant_id":                   true,
	"user":                        true,
	"user_id":                     true,
	"user_project":                true,
	"username":                    true,
	"workspace_id":                true,
	"workstation":                 true,
}

// Vault is the type of a connection that shows a vault of Cryptomator. rclone does not know it. It is no lens: only the server knows where a folder is
// there, so for everybody else the vault is a server itself. filebridge only reads in it.
const Vault = "cryptomator"

// Bases says on how many folders of other connections one of a type is built, or nil if that is not possible.
func Bases(provider string) *wire.Bases {
	if b, ok := bases[provider]; ok {
		return &b
	}
	return nil
}

// IsLens reports whether a connection of a type only says where a thing is in other connections, and perhaps how it is written there. So
// nothing opens it.
func IsLens(provider string) bool {
	return slices.Contains([]string{"alias", "combine", "crypt", "hasher"}, provider)
}

// TopOf returns what the folders at the top of a service are, if nobody can give them names there: "bucket" or "share", or else "".
func TopOf(provider string) string {
	switch provider {
	case "smb":
		return "share"
	case "azureblob", "b2", "google cloud storage", "internetarchive", "memory", "oracleobjectstorage", "qingstor", "s3", "storj", "swift":
		return "bucket"
	}
	return ""
}

// CanBeBelow reports whether a connection of a type can be built on a vault of Cryptomator. The others are opened by rclone, which knows no vault, or
// need a place where they can write.
func CanBeBelow(vault, provider string) bool {
	return vault != Vault || provider == Vault || IsLens(provider) && provider != "crypt"
}

// IsReadOnly reports whether filebridge only reads through connections of a type, because one file there is in several places. rclone
// opens them.
func IsReadOnly(provider string) bool {
	return slices.Contains([]string{"chunker", "compress", "union"}, provider)
}

// OnlyReads reports whether nothing can ever be written through a connection of a type, because of filebridge or because of the service.
func OnlyReads(provider string) bool {
	return IsReadOnly(provider) || provider == "doi" || provider == "http" || provider == Vault
}
