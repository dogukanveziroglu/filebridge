package autostart

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// label is the name of an engine for launchd, which wants one that nobody else can have.
func (e Engine) label() string { return "io.github.dogukanveziroglu." + e.name() }

// SuccessfulExit is false for a crash of Go too, which ends with the code 2. launchd would try that every ten seconds without an end, see Attempts.
// It gives nobody more than 60 seconds for the end.
const agentText = `<?xml version="1.0" encoding="UTF-8"?>
<!-- This file belongs to filebridge, and "filebridge engine at-sign-in off" deletes it. If you change it, filebridge leaves it alone from then on. -->
<!-- %SIGN% -->
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%LABEL%</string>
	<key>ProgramArguments</key>
	<array>
%START%	</array>
	<key>EnvironmentVariables</key>
	<dict>
%ENVIRONMENT%	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ExitTimeOut</key>
	<integer>60</integer>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>StandardErrorPath</key>
	<string>%LOG%</string>
</dict>
</plist>
`

// agent writes the file for launchd: man launchd.plist. log is where the engine writes what it says.
func agent(e Engine, environment [][2]string, log string) string {
	var start, env strings.Builder
	for _, word := range e.line("engine", "run") {
		fmt.Fprintf(&start, "\t\t<string>%s</string>\n", xmlText(word))
	}
	for _, v := range environment {
		fmt.Fprintf(&env, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", xmlText(v[0]), xmlText(v[1]))
	}
	return signed(e.Program, strings.NewReplacer("%LABEL%", e.label(), "%START%", start.String(), "%ENVIRONMENT%", env.String(), "%LOG%", xmlText(log)).Replace(agentText))
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // a Builder has no errors
	return b.String()
}

// bootLimit is how long launchd may need to forget the last engine, before it takes the next one with the same name.
const bootLimit = 5 * time.Second

// mac has the rules of macOS. launchctl runs that command.
func (c *computer) mac(user int, launchctl func(ctx context.Context, args ...string) (string, error)) {
	session := fmt.Sprintf("gui/%d", user)
	c.ways = func(context.Context) ([]way, error) {
		if !filepath.IsAbs(c.home) {
			return nil, errors.New("HOME is not set to the full path of your home folder")
		}
		return []way{agentFile{inFile{
			folder: filepath.Join(c.home, "Library", "LaunchAgents"), name: func(e Engine) string { return e.label() + ".plist" },
			text: func(e Engine) string { return agent(e, e.wanted(c), c.log(e)) }, reload: func(context.Context) {},
		}, session, launchctl}}, nil
	}
	c.begin = func(ctx context.Context, e Engine) (*Begun, bool, error) {
		ways, err := c.ways(ctx)
		if err != nil {
			return nil, false, err
		}
		if s, err := ways[0].look(ctx, e); err != nil || !s.On || s.Problem != "" || s.Program != e.Program {
			return nil, false, nil
		}
		service := session + "/" + e.label()
		_, _ = launchctl(ctx, "bootout", service) // it can still have an older one, or one that waits. Mostly there is none, and that is an error
		for end := time.Now().Add(bootLimit); ; {
			if _, err = launchctl(ctx, "bootstrap", session, ways[0].(agentFile).path(e)); err == nil {
				break
			}
			// Without a desktop, as over SSH, there is no session for it.
			if _, noSession := launchctl(ctx, "print", session); noSession != nil || time.Now().After(end) || ctx.Err() != nil {
				return nil, false, nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
		}
		return &Begun{Log: c.log(e), Ended: func(ctx context.Context) bool {
			out, err := launchctl(ctx, "list", e.label())
			return err != nil || !strings.Contains(out, `"PID" = `)
		}}, true, nil
	}
}

// agentFile is the way of macOS. launchd reads the file at the next sign-in by itself, so nothing starts before.
type agentFile struct {
	inFile
	session   string
	launchctl func(ctx context.Context, args ...string) (string, error)
}

// isOff reports whether launchd knows that the user does not want this one, as after "launchctl disable". Nobody has tried whether the switch in the
// System Settings can be seen there too.
func (a agentFile) isOff(ctx context.Context, e Engine) bool {
	out, err := a.launchctl(ctx, "print-disabled", a.session)
	if err != nil {
		return false
	}
	for line := range strings.Lines(out) {
		name, state, _ := strings.Cut(strings.TrimSpace(line), " => ")
		if name == `"`+e.label()+`"` {
			return state == "disabled" || state == "true"
		}
	}
	return false
}

func (a agentFile) look(ctx context.Context, e Engine) (State, error) {
	s, err := a.inFile.look(ctx, e)
	if err == nil && s.On && a.isOff(ctx, e) {
		s.Problem = "launchd does not start it, because it is switched off there. Switch it on again."
	}
	return s, err
}

func (a agentFile) on(ctx context.Context, e Engine) error {
	if err := a.inFile.on(ctx, e); err != nil || !a.isOff(ctx, e) {
		return err
	}
	_, err := a.launchctl(ctx, "enable", a.session+"/"+e.label())
	return err
}
