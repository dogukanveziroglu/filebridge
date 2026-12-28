package policy

import "testing"

func TestImportOption(t *testing.T) {
	tests := []struct {
		provider, name, value string
		want                  Import
	}{
		{"sftp", "port", "2222", Keep},
		{"sftp", "host", "nas.example", Keep},
		{"sftp", "key_file", "~/.ssh/id", Keep},
		{"http", "url", "https://example.com", Keep},
		{"s3", "secret_access_key", "key", Keep},

		// Without them the connection gets stricter, or the engine sets them itself.
		{"sftp", "known_hosts_file", "~/.ssh/known_hosts", LeaveOut},
		{"s3", "no_head", "true", LeaveOut},
		{"ftp", "no_check_certificate", "true", LeaveOut},
		{"sftp", "ciphers", "arcfour", LeaveOut},
		{"sftp", "global.http_proxy", "proxy.example", LeaveOut},
		{"s3", "override.no_check_certificate", "true", LeaveOut},
		{"ftp", "no_check_certificate", "false", Keep},
		{"sftp", "jump", "c_53swdq2r26vq", LeaveOut},

		// Without them it would be another connection.
		{"sftp", "ssh", "ssh -J hop host", Block},
		{"sftp", "ssh", "false", Block}, // the program /bin/false
		{"s3", "env_auth", "true", Block},
		{"s3", "env_auth", "false", Keep},
		{"webdav", "bearer_token_command", "oidc-token", Block},
		{"crypt", "remote", "nas:enc", Block},
		{"union", "upstreams", "nas:a", Block},

		// Commands for the server.
		{"sftp", "server_command", "sudo /usr/lib/sftp-server", LeaveOut},
		{"sftp", "server_command", "md5sum", LeaveOut},
		{"sftp", "server_command", "none", LeaveOut},
		{"sftp", "md5sum_command", "md5sum", Keep},
		{"sftp", "md5sum_command", "none", Keep},
		{"sftp", "sha1sum_command", "rclone hashsum crc32", Keep}, // rclone writes it there
		{"sftp", "md5sum_command", "md5sum; touch x", LeaveOut},
		{"sftp", "md5sum_command", "md5sum ", LeaveOut},
		{"sftp", "xxh128sum_command", "/opt/x", LeaveOut},
	}
	for _, tt := range tests {
		class := Classify(Option{Provider: tt.provider, Name: tt.name})
		if got := ImportOption(class, tt.provider, tt.name, tt.value); got != tt.want {
			t.Errorf("%s.%s=%q (%s): got %s, want %s", tt.provider, tt.name, tt.value, class, got, tt.want)
		}
	}
}

// What an import keeps must pass the checks of a new connection.
func TestImportKeepsOnlyWhatIsAllowed(t *testing.T) {
	for provider, options := range classes {
		for name := range options {
			o := Option{Provider: provider, Name: name}
			for _, value := range []string{"true", "false", "x"} {
				if ImportOption(Classify(o), provider, name, value) == Keep {
					if err := CheckOption(o, value); err != nil {
						t.Errorf("%s.%s=%s is kept: %v", provider, name, value, err)
					}
				}
			}
		}
	}
}

func TestSameServer(t *testing.T) {
	for _, test := range []struct {
		one, other string
		want       bool
	}{
		{"nas.example", "NAS.example", true}, {"nas.example", "nas2.example", false}, {"nas.example:22", "Nas.example:22", true}, {"::1", "::1", true},
		{"https://a.example/x", "HTTPS://A.example/x/", true}, {"https://a.example", "https://a.example/", true},
		{"https://a.example/x", "https://a.example/X", false}, {"https://a.example/x", "http://a.example/x", false},
		{"https://a.example/x?key=a", "https://a.example/x?key=A", false}, {"me:pass@proxy.example:1080", "me:PASS@proxy.example:1080", false},
		{"%zz", "%ZZ", false},
	} {
		if got := SameServer(test.one, test.other); got != test.want {
			t.Errorf("%s and %s: %t", test.one, test.other, got)
		}
	}
}

func TestSaysWhere(t *testing.T) {
	for _, test := range []struct {
		provider, name string
		class          Class
		want           bool
	}{
		{"sftp", "host", Plain, true}, {"sftp", "port", Plain, true}, {"sftp", "user", Plain, true}, {"sftp", "key_file", File, true}, {"ftp", "http_proxy", URL, true},
		{"drive", "team_drive", Plain, true}, {"drive", "shared_with_me", Plain, true}, {"s3", "region", Plain, true}, {"koofr", "provider", Plain, true}, {"box", "box_sub_type", Plain, true},
		{"s3", "provider", Plain, false}, {"sftp", "chunk_size", Plain, false}, {"drive", "skip_gdocs", Plain, false}, {"webdav", "vendor", Plain, false},
	} {
		if got := SaysWhere(test.class, test.provider, test.name); got != test.want {
			t.Errorf("%s of %s: %t", test.name, test.provider, got)
		}
	}
	// What becomes a part of the name of the server says where it leads too.
	for provider, name := range hostParts {
		if !SaysWhere(Plain, provider, name) {
			t.Errorf("%s of %s", name, provider)
		}
	}
}
