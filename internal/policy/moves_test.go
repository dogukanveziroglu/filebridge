package policy

import "testing"

// Another value of an option can lead to the same server, and an address can move without its server.
func TestEffectOn(t *testing.T) {
	const string1 = "DefaultEndpointsProtocol=https;AccountName=acme;AccountKey=one;EndpointSuffix=core.windows.net"
	for _, test := range []struct {
		provider, name, old, value string
		class                      Class
		want                       Effect
	}{
		{"sftp", "host", "nas.example", "other.example", Plain, Moves},
		{"sftp", "host", "nas.example", "NAS.example", Plain, Works},
		{"sftp", "port", "22", "2222", Plain, Moves},
		{"sftp", "socks_proxy", "me:a@proxy.example:1080", "me:b@proxy.example:1080", URL, SignsIn},
		{"sftp", "socks_proxy", "me:a@proxy.example:1080", "you:a@proxy.example:1080", URL, Leads},
		{"sftp", "socks_proxy", "", "proxy.example:1080", URL, Moves},
		{"sftp", "socks_proxy", "proxy.example:1080", "", URL, Moves},
		{"webdav", "url", "https://a.example/dav", "https://a.example/dav/", URL, Works},
		{"webdav", "url", "https://a.example/dav", "https://A.example:443/dav", URL, Works},
		{"webdav", "url", "http://a.example:80/dav", "http://a.example/dav/", URL, Works},
		{"webdav", "url", "https://a.example:443", "https://a.example", URL, Works},
		{"webdav", "url", "https://a.example/dav", "https://A.example:443/files", URL, Leads},
		{"webdav", "url", "https://a.example/dav", "https://a.example:80/dav", URL, Moves},
		{"webdav", "url", "https://a.example/dav", "https://a.example.evil.example/dav", URL, Moves},
		{"webdav", "url", "https://a.example/dav", "https://a.example@evil.example/dav", URL, Moves},
		{"webdav", "url", "http://localhost/dav", "https://localhost/dav", URL, Moves},
		{"webdav", "url", "https://a b/", "https://c d/", URL, Moves}, // nobody can read it
		{"webdav", "vendor", "other", "sharepoint", Plain, Moves},
		{"webdav", "vendor", "other", "nextcloud", Plain, Works},
		{"webdav", "unix_socket", "/run/a", "/run/A", File, Moves},
		{"s3", "endpoint", "minio.example:9000", "https://minio.example:9000", URL, Works},
		{"s3", "endpoint", "minio.example:9000", "minio.example:9001", URL, Moves},
		{"s3", "acl", "", "private", Plain, Opens},
		{"s3", "chunk_size", "5Mi", "8Mi", Plain, Works},
		{"azureblob", "sas_url", "https://acme.blob.core.windows.net/c?sig=a", "https://acme.blob.core.windows.net/c?sig=b", Secret, SignsIn},
		{"azureblob", "sas_url", "https://acme.blob.core.windows.net/c?sig=a", "https://other.blob.core.windows.net/c?sig=a", Secret, Moves},
		{"azureblob", "sas_url", "https://acme.blob.core.windows.net/c?sig=a", "https://acme.blob.core.windows.net/d?sig=a", Secret, Moves},
		{"azureblob", "connection_string", string1, "AccountKey=two;" + "DefaultEndpointsProtocol=https;AccountName=acme;EndpointSuffix=core.windows.net;", Secret, SignsIn},
		{"azureblob", "connection_string", string1, "DefaultEndpointsProtocol=https;AccountName=other;AccountKey=one;EndpointSuffix=core.windows.net", Secret, Moves},
		{"storj", "access_grant", "a", "b", Secret, Moves},
		{"dropbox", "client_id", "a", "b", Plain, SignsIn},
		{"azureblob", "client_id", "a", "b", Plain, Leads},
		{"sftp", "encoding", "Slash", "None", Plain, Leads},
		{"sftp", "key_file", "a", "b", File, SignsIn},
		{"sftp", "jump", "a", "b", Through, Fixed},
	} {
		if got := EffectOn(test.class, test.provider, test.name, test.old, test.value); got != test.want {
			t.Errorf("%s of %s from %q to %q: %s, want %s", test.name, test.provider, test.old, test.value, got, test.want)
		}
	}
}

func TestImportLeavesOutWhatIsPublic(t *testing.T) {
	for value, want := range map[string]Import{"public-read": LeaveOut, "something new": LeaveOut, "private": Keep, "": Keep} {
		if got := ImportOption(Plain, "s3", "acl", value); got != want {
			t.Errorf("acl = %q: %s, want %s", value, got, want)
		}
	}
}
