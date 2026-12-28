package store

import (
	"encoding/base64"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Three files as the engine has written them, in base64. In the second one, a connection leads through the other, and in the third one, a
// connection has a note and all else that a person can choose for it.
const (
	fileWithoutJumps = `
eyJmb3JtYXQiOiJmaWxlYnJpZGdlLXN0b3JlIiwidmVyc2lvbiI6MSwibm9uY2UiOiJHUFIwT0tVQXV0b2RzM04wTTVOV2ZrbnZEUHRtWG95WCIsInNsb3Rz
IjpbeyJzb3VyY2UiOiJmaWxlIiwibmFtZSI6Ii9zb21ld2hlcmUva2V5IiwiaWQiOiI4MmU0MGIwZTkyYTJhNzk0Iiwibm9uY2UiOiJzZnNQMGduMWl6SkE0
Yi9hMWVWcDBXN3paZG5IbnJSQyIsImtleSI6ImQxNSs4UStiRFJHRzlxL3ZhamFKdmdRNHJKQytSS0tKM2VQSTlnYWNWbHZwM2cxRFZCRVNydU1XMUxLSEZF
M3QifV19CrDXvWQ7gXcjHX9b0ZQcFE8LpLKkAZF8mt0O1d65mPtD6tsB673tW4WzAVyYaSfzPAw5+EHyK1RANEA2EtT5fK+X+Cb3Lh+0nySTA+1HXJ+Rei1G
rw2W6Z4+VP4PMTpBiTH+tJ3cFzJwBrYafgcBHhUaLffEkjVYfLM1reAarn+fAX5DyGUffMFug/76WX+0zrPRqWxhNI/timbufVU5dxjjx5+MszXr+iOKd9dR
WsdTQDpHX1oYDS4IQuBFRvbqGnjhgDSb8BEsYR1lgqmsZiR1oMpaFfM7EgcyvhYjKPxiamLJpb8MpzCLWc2VipQgaKfGQ7hNsj6w5VpTxpPiXzUiZfEmU28b
gb2NRa8sHjoiWwp8dfj8WU83q/SN`
	fileWithJumps = `
eyJmb3JtYXQiOiJmaWxlYnJpZGdlLXN0b3JlIiwidmVyc2lvbiI6Miwibm9uY2UiOiIrU3BuaG44aEI2SVFYbGRuOG05WSt4dkxFakhJNlRFMSIsInNsb3Rz
IjpbeyJzb3VyY2UiOiJmaWxlIiwibmFtZSI6Ii9zb21ld2hlcmUva2V5IiwiaWQiOiI4MmU0MGIwZTkyYTJhNzk0Iiwibm9uY2UiOiJjbWVvMkZoSmlDL2FD
ZU1DRTBlb0hRTEZvcEh0QzBBSiIsImtleSI6IjNmVzFFZW9KeFFaZ01jNmxjYlJzQ1lEeDRiYVpOMnFVMkRlYmZUbnNReXQ2b0o0a0d2MVFmeDlIV2NvNEJw
SVkifV19CkqMACLNQh6Q34GEOlBC45ZnzW8iCUr8xF/9T4N/pQoNizuWnqmUweImthIV8t4Nxy7uGAoj3+w4teejuAgfJ4gF+mCpiCm7f2k7Pl3DF4hC5DZX
pFfkBUzl2qx4g91Jv3TO7k5D//bOyI2eMesd9HKe2JEwOWJ2s7wl/RrVVxMd7KU0Ecn0WZs6ZNzrZNq2GXUbugk4HjZhSEF9sf/Xs8bcYdlBSgEzBaiPfXJ+
wksG44aUSJncS1pT3lJ6pJbj+Bq/z6zm7HwKTLvED9+ZosDbaovEXi1v52487NYt732aDZhlsQFiK/8D5eYsCvyVMwDwMH43rQz8twsxNSr5V5s84FfNzwYt
+ZcnimmIKJe1XHaw/2Wd3v5Y9pYfrst0hDBJFtbi+8r61wN4Q6RtFADSN7FnirNvoEIyu6PbUEMw531UlxqowRGBKfnKJcfAv+L9Sh1MMXEHdi0gdzgnYBzd
Vl4m21JK8DNHDOFzEGB/UcA0lwFbs0u2RJmjDjlDQSLSvIAlell8si/Mj2w6/gQiLL8KuX+eQ8uHLQoc3UEzu9Jp/15phY3kUES0yug6vw==`
	fileWithDetails = `
eyJmb3JtYXQiOiJmaWxlYnJpZGdlLXN0b3JlIiwidmVyc2lvbiI6Mywibm9uY2UiOiIzS1k3VTVrYS9ZcGJhV3hQM2RaYjFHdEplQjZILzQ5dyIsInNsb3Rz
IjpbeyJzb3VyY2UiOiJmaWxlIiwibmFtZSI6Ii9zb21ld2hlcmUva2V5IiwiaWQiOiI4MmU0MGIwZTkyYTJhNzk0Iiwibm9uY2UiOiJGdFgyOGx4WGJWR05i
VUJyelRPeE8rOSs5azJkakYySCIsImtleSI6InlyRmVqTWlHTXJvV0k4czM5RHM0djBRRWszaS9pZnRVemNnTzVIZ2JuN204KzZXZGRzY0dWUGlDZ1YzdVBm
c1QifV19CrxgU5NYIy256syl79xeeOCButRANl6xX6fPRCD8OfgajbbX6OyhaOb2ef41YBzG/6ZtCNcHgJZQq4yaCd7Xn0McORtf4UJ2CLgtNxfZfz4fxntn
1K0u/A72hmzQbsuYB9Lunvq2IkXqSSbrPg5v7ocR2Z5LUh+ulqJTp0qLiCIoqiVcgrwMRUtch7IUSE9MbgxD3MO4roNrDKNcNtctQ8yxgkZHxmu1e0lTAfke
YakRH95wL82n5jeWU3FZuJIGPwZEF9Dnvmns8mhJPXHqmVRZDX6j34X+3IkmUuG1w4bXIrCTb7VgJbd2hwM437ZbyhaJ15/F/eOnTwTPW6FSV5EyOtG1TZhR
/K6CCLiMF4Kpqt5UGlbKm6Ifl9lvNMYbX58U7sCIzy9zA1/hE+leFSz3nprtda07j+jYxECl0Crqe9gQ+HLi/oH+xrPmMs3I3iDj/zudLIJbsAYORrfVnWDr
jCsEe07eLbQVEp5TniMLVFuLNW1cCq11hpo/4yfg228WkZgTmjQ+YLwOOAqj`
)

// Every file that an engine has ever written can be opened, and is saved in the oldest version that says everything: whoever has
// no jump can go back to an older engine, and whoever has one must not, because that engine would connect directly.
func TestVersions(t *testing.T) {
	gate := Connection{ID: "c_gate", Label: "gate", Type: "sftp", Options: map[string]string{"host": "gate.example.com"},
		CreatedAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)}
	noted := gate
	noted.Details = Details{Note: "The door is\nin the cellar.", Groups: []string{"home", "İş"}, Start: "photos/2026", DownloadTo: "/home/anna/In"}
	inner := gate
	inner.ID, inner.Label, inner.Options = "c_inner", "inner", map[string]string{"host": "inner.example.com", "jump": "c_gate"}
	begin := func(file string) *testStore {
		t.Helper()
		data, err := base64.StdEncoding.DecodeString(file)
		must(t, err)
		s := newStore(t)
		s.keys.set(func() { s.keys.keys[keyPath] = []byte("this key opens nothing but tests") })
		s.cfg.WithoutSecrets = func(c Connection) map[string]string { return maps.Clone(c.Options) }
		write(t, s.path(), data)
		s.reopen()
		return s
	}
	wantVersion := func(s *testStore, what, path string, version int) {
		t.Helper()
		if line, _, _ := strings.Cut(string(load(t, path)), "\n"); !strings.HasPrefix(line, fmt.Sprintf(`{"format":"filebridge-store","version":%d,`, version)) {
			t.Errorf("%s: want version %d, got %s", what, version, line)
		}
	}
	wantContent := func(s *testStore, want ...Connection) {
		t.Helper()
		if got, err := s.Connections(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("connections %+v, %v", got, err)
		}
		if _, found, err := s.TrustedKey("gate.example.com:22"); err != nil || !found {
			t.Errorf("the trusted key is missing (%v)", err)
		}
	}

	s := begin(fileWithoutJumps)
	wantContent(s, gate)
	must(t, s.SetOption("c_gate", "token", "renewed"))
	must(t, s.DeleteOption("c_gate", "token"))
	must(t, s.Add(Connection{ID: "c_way", Type: "ssh"})) // nobody goes through it yet
	must(t, s.Delete("c_way"))
	wantVersion(s, "without a jump", s.path(), 1)
	must(t, s.Add(inner))
	wantVersion(s, "with a jump", s.path(), 2)
	wantVersion(s, "the copy without it", s.path()+backup, 1)
	s.reopen()
	wantContent(s, gate, inner)

	s = begin(fileWithJumps)
	wantContent(s, gate, inner)
	must(t, s.SetOption("c_gate", "token", "renewed"))
	must(t, s.DeleteOption("c_gate", "token"))
	wantVersion(s, "after a change", s.path(), 2)
	must(t, s.Delete("c_inner"))
	wantVersion(s, "after the last jump", s.path(), 1)
	wantVersion(s, "the copy, which has it", s.path()+backup, 2)
	s.reopen()
	wantContent(s, gate)

	s = begin(fileWithDetails)
	wantContent(s, noted)
	must(t, s.SetOption("c_gate", "token", "renewed"))
	must(t, s.DeleteOption("c_gate", "token"))
	wantVersion(s, "after a change", s.path(), 3)
	must(t, s.Edit("c_gate", nil, func(c *Connection) error { c.Details = Details{Groups: []string{}}; return nil }))
	wantVersion(s, "without a note and all that", s.path(), 1)
	wantVersion(s, "the copy, which has groups", s.path()+backup, 3)
	s.reopen()
	wantContent(s, gate)
	for what, one := range map[string]Details{
		"a note": {Note: "x"}, "a group": {Groups: []string{"x"}}, "a start folder": {Start: "x"}, "a download folder": {DownloadTo: "/x"},
	} {
		must(t, s.Edit("c_gate", nil, func(c *Connection) error { c.Details = one; return nil }))
		wantVersion(s, what, s.path(), 3)
	}
}
