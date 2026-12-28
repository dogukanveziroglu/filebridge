package acceptance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testcloud"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// A service has switched a client id off. Clients see at the field that another one repairs the connection, in the answer to a
// request as in a transfer that waits.
func TestClientIDThatIsRefused(t *testing.T) {
	cloud := testcloud.Start(t)
	e := start(t, cloud.Env()...)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	content := "[work]\ntype = onedrive\ndrive_id = drive1\ndrive_type = personal\ntoken = " + cloud.Token(true, true) + "\n"
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run("", "import", "rclone", conf, "--all"); code != 0 {
		t.Fatalf("the import ends with %d: %s%s", code, out, errOut)
	}
	id := ""
	for _, c := range e.connections() {
		if c.Type == "onedrive" {
			id = c.ID
		}
	}
	cloud.Change(func(b *testcloud.Behaviour) { b.Refuse = "deleted_client" })
	_, err := e.list(id, "")
	if answer, ok := errors.AsType[*wire.Error](err); !ok || answer.Code != wire.CodeRemoteAuthFailed || answer.Details == nil || answer.Details.Field != "client_id" {
		t.Errorf("the answer is %+v", err)
	}
	copied := e.copy("", wire.Location{Connection: e.add("local", t.TempDir(), nil)}, wire.Location{Connection: id, Path: "hello.txt"})
	waits := e.await(copied, "waiting", isWaiting)
	if r := waits.Reason; r == nil || r.Code != wire.CodeRemoteAuthFailed || r.Details == nil || r.Details.Field != "client_id" {
		t.Errorf("the reason is %+v", r)
	}
}
