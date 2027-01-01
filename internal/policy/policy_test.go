package policy

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		option Option
		want   Class
	}{
		{Option{Provider: "sftp", Name: "port"}, Plain},
		{Option{Provider: "sftp", Name: "host", Sensitive: true}, Plain},
		{Option{Provider: "sftp", Name: "pass", IsPassword: true}, Secret},
		{Option{Provider: "s3", Name: "secret_access_key", Sensitive: true}, Secret},
		{Option{Provider: "s3", Name: "access_key_id", Sensitive: true}, Secret},
		{Option{Provider: "seafile", Name: "url", Sensitive: true}, URL},
		{Option{Provider: "ftp", Name: "http_proxy"}, URL},
		{Option{Provider: "drive", Name: "token_url"}, URL},
		{Option{Provider: "union", Name: "upstreams"}, Reference},
		{Option{Provider: "sftp", Name: "key_file"}, File},
		{Option{Provider: "sftp", Name: "ssh"}, Exec},
		{Option{Provider: "azurefiles", Name: "use_az"}, Exec},
		{Option{Provider: "drive", Name: "env_auth"}, Plain},
		{Option{Provider: "sftp", Name: "macs"}, Weakens},
		{Option{Provider: "crypt", Name: "strict_names"}, Managed},
		{Option{Provider: "s3", Name: "override.ca_cert"}, Denied},
		{Option{Provider: "", Name: "global.password_command"}, Denied},
		// A new provider keeps its secrets even before anybody has reviewed it.
		{Option{Provider: "unheard-of", Name: "key", Sensitive: true}, Secret},
	}
	for _, tt := range tests {
		if got := Classify(tt.option); got != tt.want {
			t.Errorf("Classify(%s.%s) = %s, want %s", tt.option.Provider, tt.option.Name, got, tt.want)
		}
	}
}

func TestCheckOption(t *testing.T) {
	tests := []struct {
		provider, name, value string
		allowed               bool
	}{
		{"sftp", "port", "22", true},
		{"sftp", "key_file", "~/.ssh/id", true},
		{"http", "url", "https://example.com", true},
		{"alias", "remote", "", false},
		{"sftp", "ask_password", "false", false},
		{"sftp", "global.config", "", false},
		{"s3", "override.no_check_certificate", "false", false},
		{"s3", "env_auth", "true", false},
		{"s3", "env_auth", "1", false},
		{"s3", "env_auth", "yes", false},
		{"s3", "env_auth", "false", true},
		{"s3", "env_auth", "", true},
		{"s3", "profile", "0", false},
		{"sftp", "ssh", "false", false}, // the program /bin/false
		{"sftp", "ssh", "", true},
		{"ftp", "no_check_certificate", "true", false},
		{"ftp", "no_check_certificate", "f", true},
		{"sftp", "ciphers", "arcfour", false},
	}
	for _, tt := range tests {
		err := CheckOption(Option{Provider: tt.provider, Name: tt.name}, tt.value)
		if tt.allowed {
			if err != nil {
				t.Errorf("%s.%s=%q: %v", tt.provider, tt.name, tt.value, err)
			}
			continue
		}
		checkField(t, tt.provider+"."+tt.name+"="+tt.value, err, wire.CodeOptionDenied, tt.name)
	}
}

func TestCheckTransport(t *testing.T) {
	const denied, invalid = wire.CodeOptionDenied, wire.CodeOptionInvalid
	type opts = map[string]string
	tests := []struct {
		name     string
		provider string
		options  opts
		code     wire.Code // empty means allowed
		field    string
	}{
		{"ftp", "ftp", opts{"host": "example.com", "tls": "false", "explicit_tls": "false"}, denied, "explicit_tls"},
		{"ftp explicit TLS", "ftp", opts{"host": "example.com", "explicit_tls": "true"}, "", ""},
		{"ftp implicit TLS", "ftp", opts{"host": "example.com", "tls": "1"}, "", ""},
		{"ftp loopback", "ftp", opts{"host": "127.0.0.1"}, "", ""},
		{"ftp loopback IPv6", "ftp", opts{"host": "[::1]"}, "", ""},
		{"ftp any address", "ftp", opts{"host": "0.0.0.0"}, denied, "explicit_tls"},
		{"ftp name that looks local", "ftp", opts{"host": "localhost.example.com"}, denied, "explicit_tls"},
		{"ftp localhost of a proxy", "ftp", opts{"host": "localhost", "socks_proxy": "user:pass@example.com:1080"}, denied, "explicit_tls"},
		{"ftp local proxy", "ftp", opts{"host": "localhost", "http_proxy": "http://127.0.0.1:3128"}, "", ""},

		{"http", "http", opts{"url": "http://example.com/"}, denied, "url"},
		{"http upper case", "webdav", opts{"url": "HTTP://example.com"}, denied, "url"},
		{"http loopback", "webdav", opts{"url": "http://LocalHost:8080/dav"}, "", ""},
		{"http loopback in the user name", "webdav", opts{"url": "http://127.0.0.1@example.com/"}, denied, "url"},
		{"http IPv6 loopback", "webdav", opts{"url": "http://[::1]:80/"}, "", ""},
		{"https", "webdav", opts{"url": "https://example.com"}, "", ""},
		{"other scheme", "webdav", opts{"url": "ftp://example.com"}, invalid, "url"},
		{"no host", "webdav", opts{"url": "https:///dav"}, invalid, "url"},
		{"unreadable", "webdav", opts{"url": "https://exa mple.com"}, invalid, "url"},
		{"two schemes", "qingstor", opts{"endpoint": "https://http://example.com"}, invalid, "endpoint"},
		{"two schemes to loopback", "qingstor", opts{"endpoint": "https://http://localhost."}, invalid, "endpoint"},
		{"a scheme as host", "webdav", opts{"url": "https://http:/example.com"}, invalid, "url"},
		{"an address in the query", "webdav", opts{"url": "https://example.com/?next=https://example.com"}, "", ""},
		{"unix socket does not matter", "webdav", opts{"url": "http://example.com", "unix_socket": "/run/x"}, denied, "url"},

		{"s3 without endpoint", "s3", opts{"endpoint": ""}, "", ""},
		{"s3 host only", "s3", opts{"endpoint": "192.0.2.5:9000"}, "", ""},
		{"s3 http", "s3", opts{"endpoint": "http://192.0.2.5:9000"}, denied, "endpoint"},
		{"s3 http download", "s3", opts{"download_url": "http://cdn.example.com"}, denied, "download_url"},
		{"sia default", "sia", opts{"api_url": "http://127.0.0.1:9980"}, "", ""},
		{"oauth token address", "drive", opts{"token_url": "http://example.com/token"}, denied, "token_url"},
		{"sign-in page without a scheme", "drive", opts{"auth_url": "example.com/auth"}, invalid, "auth_url"},
		{"sign-in page that is a script", "drive", opts{"auth_url": "javascript:1/alert(1)//"}, invalid, "auth_url"},
		{"token server without a scheme", "drive", opts{"token_url": "example.com/token"}, invalid, "token_url"},
		{"token server on this computer", "drive", opts{"token_url": "http://127.0.0.1:1/token"}, "", ""},
		{"google key", "drive", opts{"service_account_credentials": `{"token_uri":"https://oauth2.googleapis.com/token"}`}, "", ""},
		{"google key http", "drive", opts{"service_account_credentials": `{"token_uri":"http://example.com/token"}`}, denied, "service_account_credentials"},
		{"google key http for storage", "google cloud storage", opts{"service_account_credentials": `{"token_uri":"http://example.com/token"}`}, denied, "service_account_credentials"},
		{"google key loopback", "drive", opts{"service_account_credentials": `{"token_uri":"http://127.0.0.1:1/token"}`}, "", ""},
		{"no google key", "drive", opts{"service_account_credentials": "x"}, "", ""},
		{"account at Google", "google cloud storage", opts{"env_auth": "true"}, "", ""},
		{"account at Google, in a region", "google cloud storage", opts{"env_auth": "true", "endpoint": "https://storage.me-central2.rep.GoogleAPIs.com/storage/v1/"}, "", ""},
		{"account at Google, somewhere else", "google cloud storage", opts{"env_auth": "true", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"account at Google, on this computer", "google cloud storage", opts{"env_auth": "true", "endpoint": "http://127.0.0.1:4443"}, invalid, "endpoint"},
		{"account at Google, at one that ends like it", "google cloud storage", opts{"env_auth": "true", "endpoint": "https://evilgoogleapis.com"}, invalid, "endpoint"},
		{"account at Google, at one that begins like it", "google cloud storage", opts{"env_auth": "true", "endpoint": "https://storage.googleapis.com.evil.example"}, invalid, "endpoint"},
		{"account at Google, with a token too", "google cloud storage", opts{"env_auth": "true", "endpoint": "https://example.com", "access_token": "x"}, invalid, "endpoint"},
		{"nobody signs in", "google cloud storage", opts{"endpoint": "http://127.0.0.1:4443", "anonymous": "true"}, "", ""},
		{"a key for this server", "google cloud storage", opts{"endpoint": "https://example.com", "service_account_file": "/a"}, "", ""},
		{"a key before env_auth", "google cloud storage", opts{"endpoint": "https://example.com", "service_account_file": "/a", "env_auth": "true"}, "", ""},
		{"a token for this server", "google cloud storage", opts{"endpoint": "https://example.com", "access_token": "x"}, "", ""},
		{"identity in Azure", "azureblob", opts{"use_msi": "true", "account": "a"}, "", ""},
		{"identity in Azure, at a server there", "azurefiles", opts{"use_msi": "true", "endpoint": "https://a.z01.file.storage.azure.net"}, "", ""},
		{"identity in Azure, somewhere else", "azureblob", opts{"use_msi": "true", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"identity in Azure, for a program", "azurefiles", opts{"msi_client_id": "x", "client_id": "y", "tenant": "z", "endpoint": "https://core.windows.net.evil.example"}, invalid, "endpoint"},
		{"a key for this server of Azure", "azureblob", opts{"account": "a", "key": "k", "endpoint": "https://example.com"}, "", ""},
		{"a shared key before MSI", "azureblob", opts{"account": "a", "key": "k", "use_msi": "true", "endpoint": "https://example.com"}, "", ""},
		{"a shared key before MSI for files", "azurefiles", opts{"account": "a", "key": "k", "use_msi": "true", "endpoint": "https://example.com"}, "", ""},
		{"a shared key before workload identity", "azureblob", opts{"account": "a", "key": "k", "msi_client_id": "x", "client_id": "y", "tenant": "z", "endpoint": "https://example.com"}, "", ""},
		{"a shared key with a client id for files", "azurefiles", opts{"account": "a", "key": "k", "msi_client_id": "x", "endpoint": "https://example.com"}, "", ""},
		{"env_auth alone before a shared key", "azurefiles", opts{"env_auth": "true", "account": "a", "key": "k", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"a key alone cannot replace MSI", "azureblob", opts{"key": "k", "use_msi": "true", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"an account alone cannot replace MSI", "azurefiles", opts{"account": "a", "use_msi": "true", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"env_auth before a shared key", "azureblob", opts{"env_auth": "true", "account": "a", "key": "k", "use_msi": "true", "endpoint": "https://example.com"}, invalid, "endpoint"},
		{"proxies are not servers", "sftp", opts{"http_proxy": "http://proxy.example.com:3128", "socks_proxy": "a:b@c:1"}, "", ""},

		{"netstorage", "netstorage", opts{"protocol": "https", "host": "example.com/path"}, "", ""},
		{"netstorage http", "netstorage", opts{"protocol": "http", "host": "example.com/path"}, denied, "protocol"},

		{"azure SAS", "azureblob", opts{"sas_url": "http://a.example.com/c?sig=x"}, denied, "sas_url"},
		{"azure string", "azureblob", opts{"connection_string": "AccountName=a;AccountKey=k=="}, "", ""},
		{"azure string http", "azureblob", opts{"connection_string": "DefaultEndpointsProtocol=http;AccountName=a;AccountKey=k=="}, denied, "connection_string"},
		{"azure emulator", "azureblob", opts{"connection_string": "DefaultEndpointsProtocol=http;AccountName=a;AccountKey=k;BlobEndpoint=http://127.0.0.1:10000/a;"}, "", ""},
		{"azure files endpoint", "azurefiles", opts{"connection_string": "AccountName=a;AccountKey=k;BlobEndpoint=https://b;FileEndpoint=http://f"}, denied, "connection_string"},

		{"hdfs", "hdfs", opts{"namenode": "node:8020"}, denied, "data_transfer_protection"},
		{"hdfs loopback", "hdfs", opts{"namenode": "localhost:8020,127.0.0.1:8021"}, "", ""},
		{"hdfs one remote node", "hdfs", opts{"namenode": "localhost:8020,node:8020"}, denied, "data_transfer_protection"},
		{"hdfs integrity only", "hdfs", opts{"namenode": "node:8020", "service_principal_name": "hdfs/x", "data_transfer_protection": "integrity"}, denied, "data_transfer_protection"},
		{"hdfs privacy without Kerberos", "hdfs", opts{"namenode": "node:8020", "data_transfer_protection": "privacy"}, denied, "data_transfer_protection"},
		{"hdfs privacy", "hdfs", opts{"namenode": "node:8020", "service_principal_name": "hdfs/x", "data_transfer_protection": "privacy"}, "", ""},

		{"account of azure", "azureblob", opts{"account": "store1"}, "", ""},
		{"account with a server in it", "azureblob", opts{"account": "evil.example/x"}, invalid, "account"},
		{"account with a server in it, for files", "azurefiles", opts{"account": "evil.example#"}, invalid, "account"},
		{"region of s3", "s3", opts{"region": "eu-central-1"}, "", ""},
		{"region with a login", "s3", opts{"region": "x@evil.example"}, invalid, "region"},
		{"region with a port", "s3", opts{"region": "evil.example:1"}, invalid, "region"},
		{"region with a backslash", "s3", opts{"region": `evil.example\x`}, invalid, "region"},
		{"region with a question mark", "s3", opts{"region": "evil.example?"}, invalid, "region"},
		{"region with a space", "s3", opts{"region": "eu central"}, invalid, "region"},
		{"region with an escape", "s3", opts{"region": "evil.example%2f"}, invalid, "region"},
		{"zone", "qingstor", opts{"zone": "evil.example/"}, invalid, "zone"},
		{"region of oracle", "oracleobjectstorage", opts{"region": "eu-frankfurt-1"}, "", ""},
		{"region of oracle that is the rest of the name", "oracleobjectstorage", opts{"region": "evil.example"}, invalid, "region"},
		{"region of zoho", "zoho", opts{"region": "com.au"}, "", ""},
		{"region of zoho that nobody knows", "zoho", opts{"region": "eu.evil.example"}, invalid, "region"},
		{"no region of zoho", "zoho", opts{"region": ""}, "", ""}, // the form asks for it, and rclone says what is missing

		{"swift", "swift", opts{"auth": "https://example.com/v3", "env_auth": "false"}, "", ""},
		{"swift from the environment", "swift", opts{"env_auth": "true"}, denied, "env_auth"},

		{"sftp", "sftp", opts{"host": "example.com"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTransport(tt.provider, tt.options)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			checkField(t, tt.name, err, tt.code, tt.field)
		})
	}
}

func TestHasUser(t *testing.T) {
	for address, want := range map[string]bool{
		"https://me@nas.example/dav": true, "https://me:pw@nas.example": true, "me@nas.example": true, "me@proxy.example:1080": true, "https://@nas.example": true,
		"https://nas.example/me@home": false, "nas.example:1080": false, "https://nas.example?a=b@c": false, "": false,
	} {
		if HasUser(address) != want {
			t.Errorf("%q: want %v", address, want)
		}
	}
	for address, want := range map[string]string{"https://me:pw@nas.example": "me", "me%40home@nas.example": "me@home", "https://@nas.example": "", "https://nas.example/me@home": ""} {
		if got := UserIn(address); got != want {
			t.Errorf("%q: got %q, want %q", address, got, want)
		}
	}
}

func TestSplitURL(t *testing.T) {
	tests := []struct{ value, clean, password string }{
		{"", "", ""},
		{"https://example.com/a@b?c=d:e@f", "https://example.com/a@b?c=d:e@f", ""},
		{"https://user@example.com", "https://user@example.com", ""},
		{"https://user:@example.com", "https://user:@example.com", ""},
		{"https://user:secret@example.com/dav", "https://user@example.com/dav", "secret"},
		{"https://user:s%40cret%2F@example.com", "https://user@example.com", "s@cret/"},
		{"https://user:s@cret@example.com", "https://user@example.com", "s@cret"},
		{"https://user:a:b@example.com", "https://user@example.com", "a:b"},
		{"https://:secret@example.com", "https://@example.com", "secret"},
		{"https://[::1]:8443/a@b", "https://[::1]:8443/a@b", ""},
		// Never another server than the one in use.
		{"https://cloud.example.com:8443/remote.php/dav/files/me@example.org/", "https://cloud.example.com:8443/remote.php/dav/files/me@example.org/", ""},
		{"https://example.com:8443/dav", "https://example.com:8443/dav", ""},
		{"localhost:9005", "localhost:9005", ""},
		{"user@localhost:9005", "user@localhost:9005", ""},
		{"user:secret@localhost:9005", "user@localhost:9005", "secret"},
		{"user:s%40@localhost:9005", "user@localhost:9005", "s%40"}, // rclone does not decode it
		{"user:s/e?c#ret@localhost:9005", "user@localhost:9005", "s/e?c#ret"},
		{"user:s://ecret@localhost:9005", "user@localhost:9005", "s://ecret"},
	}
	for _, tt := range tests {
		clean, password := SplitURL(tt.value)
		if clean != tt.clean || password != tt.password {
			t.Errorf("SplitURL(%q) = %q, %q, want %q, %q", tt.value, clean, password, tt.clean, tt.password)
		}
	}
}

// An address can only be shown without its password if it is clear where that is.
func TestCheckTransportUnclearPassword(t *testing.T) {
	const invalid = wire.CodeOptionInvalid
	tests := []struct {
		provider, option, value string
		code                    wire.Code // empty means allowed
	}{
		// A server with a port, or a user whose password contains a slash?
		{"webdav", "url", "https://cloud.example.com:8443/remote.php/dav/files/me@example.org/", invalid},
		{"webdav", "url", "https://cloud.example.com:8443/remote.php/dav/files/me%40example.org/", ""},
		{"webdav", "url", "https://cloud.example.com/remote.php/dav/files/me@example.org/", ""},
		{"webdav", "url", "https://me:1234/secret@example.com/dav", invalid},
		{"webdav", "url", "https://me:1234?secret@example.com", invalid},
		{"webdav", "url", "https://me:1234#secret@example.com", invalid},
		{"webdav", "url", "https://me:se/cret@example.com", invalid},
		{"webdav", "url", "https://me:se%2Fcr%40et@example.com/dav", ""},
		// The first @ can be part of the password too, and the slash part of the user name.
		{"webdav", "url", "https://me:p@ss/word@example.com/dav", invalid},
		{"webdav", "url", "https://me:p@ss@example.com/dav", ""},
		{"webdav", "url", "https://TEAM/me:secret@example.com/dav", invalid},
		{"webdav", "url", "https://me@example.com/a@b", ""},
		{"s3", "endpoint", "minio.example.com:9000/a@b", invalid},
		{"sftp", "http_proxy", "http://me:p@ss/word@example.com:3128", invalid},
		{"sftp", "http_proxy", "http://me:secret@example.com:3128/", ""},

		// rclone reads this option in its own way: up to the first @, and without decoding.
		{"sftp", "socks_proxy", "me:se/c?r#et@example.com:1080", ""},
		{"sftp", "socks_proxy", "me:se@cret@example.com:1080", invalid},
		{"ftp", "socks_proxy", "me:se@cret@example.com:1080", invalid},
		{"sftp", "socks_proxy", "socks5://me:secret@example.com:1080", invalid},
		{"sftp", "socks_proxy", "me:s://ecret@example.com:1080", ""},
	}
	for _, tt := range tests {
		err := CheckTransport(tt.provider, map[string]string{tt.option: tt.value, "tls": "true"})
		if tt.code == "" {
			if err != nil {
				t.Errorf("%s=%s: %v", tt.option, tt.value, err)
			}
			continue
		}
		checkField(t, tt.value, err, tt.code, tt.option)
		if text := fmt.Sprint(err); strings.Contains(text, "ss/word") || strings.Contains(text, "cret") || strings.Contains(text, "%!") {
			t.Errorf("%s: the message is %q", tt.value, text)
		}
	}
}

func checkField(t *testing.T, name string, err error, code wire.Code, field string) {
	t.Helper()
	var e *wire.Error
	if !errors.As(err, &e) {
		t.Errorf("%s: got %v, want %s", name, err, code)
		return
	}
	if e.Code != code || e.Details == nil || e.Details.Field != field {
		t.Errorf("%s: got %s %+v, want %s for %s", name, e.Code, e.Details, code, field)
	}
}
