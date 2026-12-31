package autostart

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func (c *computer) system() {
	c.mac(os.Getuid(), func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("launchctl %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return string(out), err
	})
}
