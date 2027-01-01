package policy

import (
	"encoding/json"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// CheckTransport returns an option_denied error when a connection with these
// options would talk to a server other than loopback without encryption. The
// options include provider defaults for everything the user did not set. An address
// that cannot be read, or that does not show clearly what its password is, gives
// option_invalid.
//
// How the backends of rclone 1.76.1 can end up without encryption:
//   - ftp, unless one of its two TLS options is on;
//   - hdfs, unless it uses Kerberos with the protection level "privacy";
//   - netstorage, with protocol=http;
//   - azureblob and azurefiles, through a SAS URL or a connection string;
//   - drive and google cloud storage, whose service account key names the address
//     that gets the sign-in (see CheckGoogleKey for a key in a file);
//   - swift, with an address from the environment;
//   - every option of class URL that says http://. An address without a scheme
//     becomes https or an error in all of them, except for the two of a sign-in
//     (see CheckSignInServer).
//
// It also refuses a value that makes another address of the one that people expect (see checkParts).
//
// Three cases pass on purpose. smb signs in without sending the password, but only
// the server decides whether files are encrypted, so the options do not tell. mega
// may move files over plain HTTP, but it encrypts and checks them itself. A proxy
// sees only the encrypted connection inside, and SOCKS has no encryption at all.
//
// Addresses that a server hands out later cannot be checked here: swift's storage
// URL and seafile's transfer links can be http:// although the sign-in was not.
func CheckTransport(provider string, options map[string]string) error {
	if err := checkParts(provider, options); err != nil {
		return err
	}
	switch provider {
	case "ftp":
		if err := checkFTP(options); err != nil {
			return err
		}
	case "hdfs":
		if err := checkHDFS(options); err != nil {
			return err
		}
	case "netstorage":
		if err := checkAddress("protocol", options["protocol"]+"://"+options["host"]); err != nil {
			return err
		}
	case "swift":
		if isOn(options["env_auth"]) {
			return wire.Errorf(wire.CodeOptionDenied,
				"with env_auth the server address comes from the environment, where it cannot be checked").WithField("env_auth")
		}
	case "azureblob", "azurefiles":
		if err := checkAzure(provider, options); err != nil {
			return err
		}
	case "drive", "google cloud storage":
		if err := CheckGoogleKey("service_account_credentials", []byte(options["service_account_credentials"])); err != nil {
			return err
		}
	}
	if err := checkSignInOfComputer(provider, options); err != nil {
		return err
	}
	signIn, _ := SignInOf(provider)
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if options[name] == "" || Classify(Option{Provider: provider, Name: name}) != URL {
			continue
		}
		if err := CheckLogin(name, options[name]); err != nil {
			return err
		}
		if name == "socks_proxy" || name == "http_proxy" {
			continue
		}
		check := checkAddress
		if name == "auth_url" || name == "token_url" {
			check = CheckSignInServer
		}
		if err := check(name, options[name]); err != nil {
			return err
		}
		// These have to be the plain address of a server. The usual page of a service, with values in its address, can be asked to
		// let in the program of somebody else and to send the answer to his server.
		if (signIn.Browser || name == "auth_url" || name == "token_url") && strings.ContainsAny(options[name], "?#") {
			return wire.Errorf(wire.CodeOptionInvalid, "%s cannot contain ? or #: what follows can lead the sign-in to somebody else", name).WithField(name)
		}
	}
	return nil
}

func checkFTP(options map[string]string) error {
	if isOn(options["tls"]) || isOn(options["explicit_tls"]) {
		return nil
	}
	// Behind a proxy, "localhost" is the proxy's idea of it.
	local := isLoopback(options["host"])
	for _, name := range []string{"socks_proxy", "http_proxy"} {
		if options[name] != "" {
			u, err := parseAddress(options[name])
			local = local && err == nil && isLoopback(u.Hostname())
		}
	}
	if local {
		return nil
	}
	return unencrypted("explicit_tls")
}

func checkHDFS(options map[string]string) error {
	if options["service_principal_name"] != "" && options["data_transfer_protection"] == "privacy" {
		return nil
	}
	for node := range strings.SplitSeq(options["namenode"], ",") {
		host, _, err := net.SplitHostPort(strings.TrimSpace(node))
		if err != nil || !isLoopback(host) {
			return unencrypted("data_transfer_protection")
		}
	}
	return nil
}

func checkAzure(provider string, options map[string]string) error {
	if s := options["sas_url"]; s != "" {
		if err := checkAddress("sas_url", s); err != nil {
			return err
		}
	}
	s := options["connection_string"]
	if s == "" {
		return nil
	}
	parts := map[string]string{"DefaultEndpointsProtocol": "https", "EndpointSuffix": "core.windows.net"}
	for part := range strings.SplitSeq(s, ";") {
		if key, value, ok := strings.Cut(part, "="); ok {
			parts[key] = value
		}
	}
	service := "blob"
	address := parts["BlobEndpoint"]
	if provider == "azurefiles" {
		service, address = "file", parts["FileEndpoint"]
	}
	if address == "" {
		address = parts["DefaultEndpointsProtocol"] + "://" + parts["AccountName"] + "." + service + "." + parts["EndpointSuffix"]
	}
	return checkAddress("connection_string", address)
}

// CheckGoogleKey is CheckTransport for the content of a service account key. The option
// that holds it, or names the file, is named in the error. Anything else than such a key
// passes, because the backend refuses it.
func CheckGoogleKey(option string, key []byte) error {
	var content struct {
		TokenURI string `json:"token_uri"`
	}
	if json.Unmarshal(key, &content) != nil || content.TokenURI == "" {
		return nil
	}
	return checkAddress(option, content.TokenURI)
}

// ofService says how the names of the servers for files end at two services.
var ofService = map[string][]string{
	"azureblob":            ofAzure,
	"azurefiles":           ofAzure,
	"google cloud storage": {".googleapis.com"},
}

var ofAzure = []string{".core.windows.net", ".storage.azure.net", ".core.usgovcloudapi.net", ".core.chinacloudapi.cn"}

// StaysAtService reports whether a connection to Google Cloud Storage or Azure leads to a server of the service itself. Only there may a sign-in go that
// this computer has already: the account with which the programs of Google are signed in, or the identity that Azure gives to a computer. Nobody has
// given that to the connection, and it opens much more than the files of one.
func StaysAtService(provider string, options map[string]string) bool {
	if options["endpoint"] == "" {
		return true
	}
	u, err := parseAddress(options["endpoint"])
	return err == nil && slices.ContainsFunc(ofService[provider], func(end string) bool { return strings.HasSuffix(strings.ToLower(u.Hostname()), end) })
}

// checkSignInOfComputer refuses another server if a connection says that it signs in like that. For Google, rclone does it also if a connection has no
// sign-in, see check in internal/rcl/guard.go.
func checkSignInOfComputer(provider string, options map[string]string) error {
	instead := "a key of its own"
	switch provider {
	case "google cloud storage":
		// rclone uses the key before env_auth. The guard checks the file and gives the backend the very bytes it read.
		if !isOn(options["env_auth"]) || isOn(options["anonymous"]) || options["service_account_credentials"] != "" || options["service_account_file"] != "" {
			return nil
		}
		instead = "a sign-in of its own, or switch anonymous on"
	case "azureblob", "azurefiles":
		// Both backends use azureblob/auth.NewClient. A shared key takes precedence over use_msi, but env_auth comes first.
		if isOn(options["use_msi"]) && !isOn(options["env_auth"]) && options["account"] != "" && options["key"] != "" {
			return nil
		}
		if !isOn(options["use_msi"]) && options["msi_client_id"] == "" {
			return nil
		}
	default:
		return nil
	}
	if StaysAtService(provider, options) {
		return nil
	}
	return wire.Errorf(wire.CodeOptionInvalid, "this server does not belong to the service (*%s), and it would get the sign-in that this computer has there; leave endpoint out, or give the connection %s",
		ofService[provider][0], instead).WithField("endpoint")
}

// checkAddress accepts https, and http to loopback. It never repeats the address,
// which can contain a password.
func checkAddress(name, address string) error {
	u, err := parseAddress(address)
	switch {
	// An empty port is refused because of "https://http://host": to us the host is "http:",
	// but qingstor uses the last scheme and would connect without encryption.
	case err != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || u.Scheme != "https" && u.Scheme != "http":
		return wire.Errorf(wire.CodeOptionInvalid, "%s is not a valid https:// address", name).WithField(name)
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		return unencrypted(name)
	}
	return nil
}

// CheckLogin refuses an address if it is not clear which part of it is the password. In
// https://a:1234/b@c, "a" can be the server, or a user whose password contains a slash that
// should have been escaped. SplitURL would show the password or the wrong server.
func CheckLogin(name, address string) error {
	if name == "socks_proxy" {
		// rclone ends the login at the first @, does not decode it, and knows no scheme.
		if strings.Count(address, "@") > 1 || afterScheme(address) > 0 {
			return wire.Errorf(wire.CodeOptionInvalid,
				"%s must have the form user:password@host:port, without a scheme, and the password cannot contain @", name).WithField(name)
		}
		return nil
	}
	rest := address[afterScheme(address):]
	end, at := strings.IndexAny(rest, "/?#"), strings.LastIndex(rest, "@")
	if end >= 0 && at > end && strings.Contains(rest[:at], ":") {
		return wire.Errorf(wire.CodeOptionInvalid,
			"%s has an @ after the server name that could also end a password: write @ as %%40 in a path, and / ? # @ as %%2F %%3F %%23 %%40 in a user name or password",
			name).WithField(name)
	}
	return nil
}

func parseAddress(address string) (*url.URL, error) { return url.Parse(whole(address)) }

func unencrypted(field string) error {
	return wire.Errorf(wire.CodeOptionDenied,
		"this connection is not encrypted; only servers on this computer may be used without encryption").WithField(field)
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}

func isOn(value string) bool {
	on, err := strconv.ParseBool(value)
	return err == nil && on
}

// SplitURL returns the address without its password, and the password. For a value
// without one it returns the value unchanged and "". A value without a scheme is read as
// user:password@host:port, which is rclone's form for SOCKS proxies; the password may
// contain any character there. It does not guess: CheckTransport refuses an address that
// can be read in two ways.
func SplitURL(value string) (clean, password string) {
	start, end := afterScheme(value), len(value)
	if start > 0 {
		if i := strings.IndexAny(value[start:], "/?#"); i >= 0 {
			end = start + i
		}
	}
	at := strings.LastIndex(value[:end], "@")
	if at < start {
		return value, ""
	}
	user, password, _ := strings.Cut(value[start:at], ":")
	if password == "" {
		return value, ""
	}
	if start > 0 {
		if decoded, err := url.PathUnescape(password); err == nil {
			password = decoded
		}
	}
	return value[:start] + user + value[at:], password
}

// HasUser reports whether an address has a user in front of its server, as in https://user@host. The name can be empty.
func HasUser(address string) bool {
	u, err := parseAddress(address)
	return err == nil && u.User != nil
}

// UserIn returns the name of that user, or "".
func UserIn(address string) string {
	if u, err := parseAddress(address); err == nil && u.User != nil {
		return u.User.Username()
	}
	return ""
}

// afterScheme returns the position after "https://" or the like, or 0 if there is none. In
// user:a://b@host, the password contains the "://".
func afterScheme(address string) int {
	i := strings.Index(address, ":")
	if i < 0 || !strings.HasPrefix(address[i:], "://") {
		return 0
	}
	return i + len("://")
}
