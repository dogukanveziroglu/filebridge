package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (a *app) trustCommand() *cobra.Command {
	var replace bool
	c := &cobra.Command{
		Use:   "trust CHALLENGE",
		Short: "Trust the server key of a challenge that another command has shown",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			decision := wire.DecisionAccept
			if replace {
				decision = wire.DecisionReplace
			}
			err := a.answer(cmd.Context(), args[0], decision)
			if err == nil {
				a.done("The server is trusted now.")
			}
			return err
		},
	}
	c.Flags().BoolVar(&replace, "replace", false, "replace the trusted key of a server whose key has changed")
	return c
}

func (a *app) answer(ctx context.Context, id, decision string) error {
	_, err := a.call(ctx, http.MethodPost, "/v1/trust/"+url.PathEscape(id), wire.TrustDecision{Decision: decision}, nil)
	return err
}

// challenge returns the question in a trust_required error, or nil.
func challenge(err error) *wire.Challenge {
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeTrustRequired && e.Details != nil {
		return e.Details.Challenge
	}
	return nil
}

// withTrust runs do. When it fails because the server's key is not trusted and
// somebody sits at the terminal, it asks and runs do again.
func (a *app) withTrust(ctx context.Context, do func() error) error {
	for {
		err := do()
		c := challenge(err)
		if c == nil || a.json || !term.IsTerminal(int(a.in.Fd())) {
			return err
		}
		a.describe(c)
		decision, word := wire.DecisionAccept, "yes"
		if c.OldFingerprint != "" {
			decision, word = wire.DecisionReplace, "replace"
		}
		say(a.errOut, "To trust this key from now on, type %q: ", word)
		reply, err := a.readLine(ctx)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if strings.TrimSpace(reply) != word {
			return errors.New("the server is not trusted, so no login was attempted")
		}
		if err := a.answer(ctx, c.ID, decision); err != nil {
			return err
		}
	}
}

// describe shows a challenge.
func (a *app) describe(c *wire.Challenge) {
	if c.OldFingerprint == "" {
		say(a.errOut, "\nThe server %s is not known yet.\n", c.Address)
		say(a.errOut, "  %s key: %s\n", c.KeyType, c.Fingerprint)
		say(a.errOut, "Compare this fingerprint with one you got from the owner of the server.\n")
		return
	}
	say(a.errOut, "\nWARNING: THE KEY OF THE SERVER %s HAS CHANGED.\n", c.Address)
	say(a.errOut, "  old key: %s\n", c.OldFingerprint)
	say(a.errOut, "  new key: %s (%s)\n", c.Fingerprint, c.KeyType)
	say(a.errOut, "The server may have been set up again, or somebody may be reading this connection.\nAsk the owner of the server before you go on.\n")
}

// explainTrust shows the challenge in an error, if there is one, and how to answer it with
// a command.
func (a *app) explainTrust(err error) {
	c := challenge(err)
	if c == nil {
		return
	}
	a.describe(c)
	args := []string{"trust", c.ID}
	if c.OldFingerprint != "" {
		args = append(args, "--replace")
	}
	say(a.errOut, "If the fingerprint is right, trust the server with: %s\n", a.command(args...))
}

// askSecret reads the value of a secret option: without echo from a terminal,
// otherwise one line from standard input.
func (a *app) askSecret(ctx context.Context, name string) (string, error) {
	fd := int(a.in.Fd())
	if !term.IsTerminal(fd) {
		value, err := a.readLine(ctx)
		if errors.Is(err, io.EOF) || err == nil && value == "" {
			return "", errors.New("no value for " + name + " on standard input")
		}
		return value, err
	}
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	say(a.errOut, "%s: ", name)
	value, err := wait(ctx, func() (string, error) {
		b, err := term.ReadPassword(fd)
		return string(b), err
	})
	say(a.errOut, "\n")
	if err != nil {
		// After Ctrl+C the read is still going on and has the echo turned off.
		term.Restore(fd, state)
		return "", err
	}
	if value == "" {
		return "", errors.New("no value for " + name)
	}
	return value, nil
}

// readLine reads a line of standard input. The last one does not need a line end.
func (a *app) readLine(ctx context.Context) (string, error) {
	return wait(ctx, func() (string, error) { return readLine(a.lines) })
}

func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), err
}

// wait runs a read that cannot be interrupted and stops waiting for it when ctx ends.
func wait(ctx context.Context, read func() (string, error)) (string, error) {
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := read()
		done <- result{text, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		return r.text, r.err
	}
}
