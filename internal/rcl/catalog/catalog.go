// Package catalog turns rclone's provider registry into form schemas and checks
// options against it. See docs/design/engine.md, section 7, "Form schema".
package catalog

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configstruct"
)

// Catalog answers questions about providers. The zero value is ready to use once
// rcl.Start has run.
type Catalog struct{}

// Providers lists every visible provider, sorted by title.
func (Catalog) Providers() []wire.ProviderSummary {
	var providers []wire.ProviderSummary
	for _, ri := range fs.Registry {
		if !ri.Hide {
			providers = append(providers, wire.ProviderSummary{Type: ri.Name, Title: title(ri)})
		}
	}
	slices.SortFunc(providers, func(a, b wire.ProviderSummary) int {
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return providers
}

// Provider returns the form of one provider, or not_found. Options that rclone hides
// from its own form are in it too, marked as advanced, because they can be stored
// and callers need their class.
func (Catalog) Provider(typ string) (wire.Provider, error) {
	ri, err := find(typ)
	if err != nil {
		return wire.Provider{}, err
	}
	p := wire.Provider{Type: ri.Name, Title: title(ri), Fields: make([]wire.Field, 0, len(ri.Options)), BuildsOn: policy.Bases(ri.Name)}
	for i := range ri.Options {
		p.Fields = append(p.Fields, field(ri.Name, &ri.Options[i]))
	}
	return p, nil
}

// Named returns the provider that a file of rclone means with a type. Such a file can also have a short
// name, or an old one that rclone still understands.
func (Catalog) Named(typ string) (name string, ok bool) {
	ri, err := fs.Find(typ)
	if err != nil {
		return "", false
	}
	if !ri.Hide {
		return ri.Name, true
	}
	for _, other := range fs.Registry {
		if !other.Hide && slices.Contains(other.Aliases, ri.Name) {
			return other.Name, true
		}
	}
	return "", false
}

// Validate checks the options of a new connection: provider, names, classes, value
// formats, missing required options and transport security. Errors name the field. What the
// connection is built on is no option, so its caller looks after that.
func (Catalog) Validate(typ string, options map[string]string) error {
	ri, err := find(typ)
	if err != nil {
		return err
	}
	variant := options["provider"]
	if o := ri.Options.Get("provider"); variant == "" && o != nil {
		variant = defaultValue(o)
	}
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if err := checkValue(ri, name, options[name], variant); err != nil {
			return err
		}
	}

	effective := map[string]string{}
	maps.Copy(effective, options)
	for i := range ri.Options {
		o := &ri.Options[i]
		if !fs.MatchProvider(o.Provider, variant) {
			continue
		}
		isElsewhere := classify(ri.Name, o) == policy.Reference && policy.Bases(ri.Name) != nil
		if required(ri.Name, o) && !isElsewhere && options[o.Name] == "" {
			missing := o.Name
			if o.Provider != "" && variant == "" {
				missing = "provider" // which options are needed depends on it
			}
			return wire.Errorf(wire.CodeOptionInvalid, "%s is required", missing).WithField(missing)
		}
		if _, ok := effective[o.Name]; !ok {
			effective[o.Name] = defaultValue(o)
		}
	}
	return policy.CheckTransport(ri.Name, effective)
}

// find accepts only the exact name of a visible provider. fs.Find also takes
// prefixes and aliases, and then one provider could be stored under several names.
func find(typ string) (*fs.RegInfo, error) {
	for _, ri := range fs.Registry {
		if ri.Name == typ && !ri.Hide {
			return ri, nil
		}
	}
	return nil, wire.Errorf(wire.CodeNotFound, "there is no provider %q", typ).WithField("type")
}

// title is rclone's description. The one for S3 goes on with every compatible
// service, which is too long for a list.
func title(ri *fs.RegInfo) string {
	short, _, _ := strings.Cut(ri.Description, " including ")
	return short
}

// checkValue checks one option that the user has set.
func checkValue(ri *fs.RegInfo, name, value, variant string) error {
	o := lookup(ri, name, variant)
	known := o != nil
	if !known {
		o = &fs.Option{Name: name} // global.* and override.* are denied, not unknown
	}
	if err := policy.CheckOption(policyOption(ri.Name, o), value); err != nil {
		return err
	}
	if !known {
		return wire.Errorf(wire.CodeOptionInvalid, "%s has no option %s", ri.Name, name).WithField(name)
	}
	if value == "" {
		return nil // the same as not set, for rclone too
	}
	// This is how rclone reads the value when it opens the backend. Option.Set would
	// change the registry.
	_, err := configstruct.StringToInterface(o.Default, value)
	if err != nil {
		if classify(ri.Name, o) == policy.Secret {
			err = errors.New("it cannot be read") // rclone's text can repeat the value
		} else if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return wire.Errorf(wire.CodeOptionInvalid, "the value of %s is not valid: %w", name, err).WithField(name)
	}
	if onlyChoices(ri.Name, o) && !slices.ContainsFunc(o.Examples, func(e fs.OptionExample) bool {
		return e.Value == value && fs.MatchProvider(e.Provider, variant)
	}) {
		return wire.Errorf(wire.CodeOptionInvalid, "the value of %s is not one of its choices", name).WithField(name)
	}
	return nil
}

// lookup finds an option by name, preferring the entry for the chosen variant.
func lookup(ri *fs.RegInfo, name, variant string) *fs.Option {
	for i := range ri.Options {
		if o := &ri.Options[i]; o.Name == name && fs.MatchProvider(o.Provider, variant) {
			return o
		}
	}
	return ri.Options.Get(name)
}

func policyOption(provider string, o *fs.Option) policy.Option {
	return policy.Option{Provider: provider, Name: o.Name, IsPassword: o.IsPassword, Sensitive: o.Sensitive}
}

func classify(provider string, o *fs.Option) policy.Class {
	return policy.Classify(policyOption(provider, o))
}

// needed are options that rclone does not call required, although nothing works without them.
var needed = map[string]string{
	"kdrive": "drive_id", // every request names it, and no question asks for it
	"zoho":   "region",   // the names of all servers end with it, and the sign-in begins there
}

// required is true for every reference: archive does not ask for its own, but would
// then read the root of the connection as an rclone remote.
func required(provider string, o *fs.Option) bool {
	return o.Required && defaultValue(o) == "" || classify(provider, o) == policy.Reference || needed[provider] == o.Name
}

// onlyChoices reports whether an option takes nothing but its choices. rclone also takes any other region of Zoho, but
// policy.CheckTransport does not. And it says only when it opens an encrypted folder that it does not know how the names are written.
func onlyChoices(provider string, o *fs.Option) bool {
	return o.Exclusive || provider == "zoho" && o.Name == "region" || provider == "crypt" && (o.Name == "filename_encryption" || o.Name == "filename_encoding")
}

// defaultValue ignores a value set at run time.
func defaultValue(o *fs.Option) string {
	o = o.Copy()
	o.Value = nil
	return o.String()
}

func field(provider string, o *fs.Option) wire.Field {
	class := classify(provider, o)
	f := wire.Field{
		Name:        o.Name,
		Kind:        kind(provider, o, class),
		Help:        strings.Replace(o.Help, oldKeysOnly, "", 1),
		Default:     defaultValue(o),
		Required:    required(provider, o),
		Advanced:    o.Advanced || o.Hide&fs.OptionHideConfigurator != 0,
		Class:       string(class),
		Provider:    o.Provider,
		OnlyChoices: onlyChoices(provider, o),
	}
	if policy.RunsOnServer(provider, o.Name) {
		f.Help += "\n\nThe server runs this command with everything that your account may do there. Take it only from somebody whom you trust."
	}
	for _, e := range o.Examples {
		f.Choices = append(f.Choices, wire.Choice{Value: e.Value, Help: e.Help, Provider: e.Provider})
	}
	if class == policy.Through {
		f.Accepts = []string{"sftp", "ssh"}
	}
	switch f.Kind {
	case wire.KindChoice:
		f.OnlyChoices = true
	case wire.KindMultiChoice:
		f.OnlyChoices = true
		f.Choices = bitChoices(o)
	}
	return f
}

// oldKeysOnly is in rclone's help for the passphrase of an SSH key. It is wrong: the library opens both formats, and ssh-keygen
// writes the new one.
const oldKeysOnly = `

Only PEM encrypted key files (old OpenSSH format) are supported. Encrypted keys
in the new OpenSSH format can't be used.`

// kind maps rclone's option types. Everything secret is masked, not only passwords.
func kind(provider string, o *fs.Option, class policy.Class) wire.Kind {
	if class == policy.Reference || class == policy.Through {
		return wire.KindConnectionRef
	}
	switch o.Default.(type) {
	case fs.Choices:
		return wire.KindChoice
	case fs.BitsChoices:
		return wire.KindMultiChoice
	}
	switch o.Type() {
	case "string":
		switch {
		case class == policy.Secret:
			return wire.KindPassword
		case onlyChoices(provider, o):
			return wire.KindChoice
		}
		return wire.KindText
	case "bool":
		return wire.KindBool
	case "int", "int64", "uint32", "uint64":
		return wire.KindInt
	case "float64":
		return wire.KindFloat
	case "SizeSuffix":
		return wire.KindSize
	case "Duration":
		return wire.KindDuration
	case "Time":
		return wire.KindTime
	case "Tristate":
		return wire.KindTristate
	case "CommaSepList", "SpaceSepList", "stringArray":
		return wire.KindList
	case "Encoding":
		return wire.KindEncoding
	}
	return wire.KindText
}

// bitChoices lists the single values that can be combined. The examples rclone gives
// contain some of the combinations as well.
func bitChoices(o *fs.Option) []wire.Choice {
	var choices []wire.Choice
	for _, bit := range o.Default.(fs.BitsChoices).Choices() {
		c := wire.Choice{Value: bit.Name}
		for _, e := range o.Examples {
			if e.Value == c.Value {
				c.Help = e.Help
			}
		}
		choices = append(choices, c)
	}
	return choices
}
