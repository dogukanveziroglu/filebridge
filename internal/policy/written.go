package policy

// Written says what becomes of an option when rclone uses a connection.
type Written int

const (
	// ByUser is for what rclone never changes by itself.
	ByUser Written = iota
	// Lasting is for what rclone finds out and saves, such as the id of the user's folder. A connection that nobody has used
	// yet lacks it.
	Lasting
	// Passing is for what belongs to a session or says how a server behaves. It says nothing about the place or the account.
	Passing
)

// writtenBack are the options that rclone 1.76.1 writes by itself, when a connection is opened or somebody signs in. A test
// compares them with its source.
var writtenBack = map[string]map[string]Written{
	"azureblob":   {"hns": Passing},
	"filefabric":  {"version": Passing, "token": Passing, "token_expiry": Passing},
	"gofile":      {"account_id": Lasting, "root_folder_id": Lasting},
	"iclouddrive": {"_auth_session": Passing, "cookies": Passing},
	"internxt":    {"bucket": Lasting, "mnemonic": Lasting, "token": Passing}, // a new session each time, with the password
	"jottacloud":  {"configVersion": Passing, "client_id": Lasting, "tokenURL": Lasting, "device": Lasting, "mountpoint": Lasting},
	"linkbox":     {"web_token": Passing},
	"mailru":      {"token": Passing}, // as for internxt
	"mega":        {"session_id": Passing, "master_key": Passing},
	"onedrive":    {"drive_id": Lasting, "drive_type": Lasting},
	"pcloud":      {"hostname": Lasting},
	"pikpak":      {"device_id": Passing, "captcha_token": Passing, "token": Passing}, // as for internxt
	"protondrive": {"client_uid": Passing, "client_access_token": Passing, "client_refresh_token": Passing, "client_salted_key_pass": Passing},
	"sftp":        {"shell_type": Passing, "asks": Passing}, // the second one is of filebridge, see store.AsksOption
	"shade":       {"token": Passing, "token_expiry": Passing},
	"sharefile":   {"endpoint": Lasting},
	"ssh":         {"asks": Passing},
	"sugarsync":   {"authorization": Passing, "authorization_expiry": Passing, "user": Lasting, "root_id": Lasting, "deleted_id": Lasting},
	"zoho":        {"root_folder_id": Lasting},
}

// WrittenBack returns whether rclone writes an option by itself. Two connections with different values can lead to the same
// place then.
func WrittenBack(provider, name string) Written { return writtenBack[provider][name] }

// JottacloudSignIn is what rclone writes into each connection to Jottacloud itself, as tokenURL. Its partners have servers of
// their own. A test compares it with the source of rclone.
const JottacloudSignIn = "https://id.jottacloud.com/auth/realms/jottacloud/protocol/openid-connect/token"
