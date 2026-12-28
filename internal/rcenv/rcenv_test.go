package rcenv

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestInit(t *testing.T) {
	if os.Getenv("FILEBRIDGE_TEST_CHILD") != "" {
		for _, entry := range os.Environ() {
			if strings.Contains(strings.ToUpper(entry), "RCLONE") || strings.HasPrefix(entry, "GOOGLE_") {
				_, _ = os.Stdout.WriteString(entry + "\n")
			}
		}
		_, _ = os.Stdout.WriteString("UserConfig=" + UserConfig + "\n")
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestInit$")
	cmd.Env = append(os.Environ(),
		"FILEBRIDGE_TEST_CHILD=1",
		"RCLONE_TRANSFERS=9",
		"RCLONE_CONFIG=/some/file",
		"RCLONE_CONFIG_X_TYPE=local",
		"_RCLONE_DAEMON=1",
		"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1",
		"GOOGLE_CLOUD_PROJECT=kept",
		"MY_RCLONE_NOTE=kept",
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(out))
	slices.Sort(got)
	want := []string{"GOOGLE_CLOUD_PROJECT=kept", "MY_RCLONE_NOTE=kept", "RCLONE_CONFIG=" + os.DevNull, "UserConfig=/some/file"}
	if !slices.Equal(got, want) {
		t.Errorf("environment after init = %q, want %q", got, want)
	}
}
