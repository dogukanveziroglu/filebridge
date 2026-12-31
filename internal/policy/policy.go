// Package policy decides what may be done with each provider option. It does not
// import rclone. See docs/design/engine.md, section 5, "Option classes".
//
// The tables in this package were made by reading every backend of rclone 1.76.1.
// Tests compare them with the reviewed lists in testdata, so an upgrade that adds
// something of interest fails until somebody has looked at it.
package policy

import (
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Class is the rule an option falls under.
type Class string

// The option classes.
const (
	Plain     Class = "plain"
	Secret    Class = "secret"
	URL       Class = "url"
	Reference Class = "reference"
	Through   Class = "through" // another connection, by its id, over which the server is reached
	File      Class = "file"
	Exec      Class = "exec"
	Weakens   Class = "weakens"
	Managed   Class = "managed"
	Denied    Class = "denied"
)

// Option is what the policy needs to know about a provider option.
type Option struct {
	Provider   string
	Name       string
	IsPassword bool
	Sensitive  bool
}

// Classify returns the class of an option.
func Classify(o Option) Class {
	if strings.HasPrefix(o.Name, "global.") || strings.HasPrefix(o.Name, "override.") {
		return Denied
	}
	if class, ok := classes[o.Provider][o.Name]; ok {
		return class
	}
	if class, ok := classes[anyProvider][o.Name]; ok {
		return class
	}
	if o.IsPassword || o.Sensitive && !notSecret[o.Name] {
		return Secret
	}
	return Plain
}

// CheckOption returns an error when a user may not set the option at all:
// reference, exec, weakens, managed and denied options, and every global.* and
// override.* key. An empty exec or weakens option, or a switch that is off, changes
// nothing and passes.
func CheckOption(o Option, value string) error {
	var reason string
	switch Classify(o) {
	case Exec:
		if harmless(o.Name, value) {
			return nil
		}
		reason = "can run a program on this computer"
	case Weakens:
		if harmless(o.Name, value) {
			return nil
		}
		reason = "makes the connection less secure"
	case Reference:
		if reason = "is chosen with builds_on"; Bases(o.Provider) == nil {
			reason = "needs another connection, which is not supported yet"
		}
	case Managed:
		reason = "is set by filebridge itself"
	case Denied:
		reason = "changes settings outside the connection"
	default:
		return nil
	}
	return wire.Errorf(wire.CodeOptionDenied, "the option %s is not allowed: it %s", o.Name, reason).WithField(o.Name)
}

// harmless reports whether value leaves an exec or weakens option switched off. Only
// a real switch may say "false": as a command that would be a program name.
func harmless(name, value string) bool {
	if value == "" {
		return true
	}
	on, err := strconv.ParseBool(value)
	return switches[name] && err == nil && !on
}
