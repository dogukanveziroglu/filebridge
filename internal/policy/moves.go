package policy

import (
	"cmp"
	"slices"
	"strings"
)

// Effect says what another value of an option does to a saved connection. See docs/design/connections.md, "Changing where a connection
// leads".
type Effect string

// The effects of a change.
const (
	Works   Effect = "works"    // how it works
	Opens   Effect = "opens"    // who can read what is uploaded, see MakesPublic
	SignsIn Effect = "signs_in" // how it signs in
	Leads   Effect = "leads"    // to other files, or to those of somebody else
	Moves   Effect = "moves"    // to another server, which would get the saved passwords, see MovesServer
	Fixed   Effect = "fixed"    // it stays as it is
)

// EffectOf returns the strongest effect that another value of an option can have. class is the one of the option.
func EffectOf(class Class, provider, name string) Effect {
	switch {
	case slices.Contains([]Class{Through, Reference, Exec, Weakens, Managed, Denied}, class):
		return Fixed
	case private[provider][name] != nil:
		return Opens
	case namesServer(class, provider, name):
		return Moves
	case provider == "sugarsync" && name == "root_id":
		return Leads
	case class == Secret, class == File, name == "pubkey", name == "key_use_agent", name == "client_id" && !InPlace(class, provider, name):
		return SignsIn
	case name == "encoding", SaysWhere(class, provider, name): // a name in another encoding is the name of another file
		return Leads
	}
	return Works
}

// EffectOn is EffectOf for a certain change. An address can name the same server with another user in it, or with another password.
func EffectOn(class Class, provider, name, old, value string) Effect {
	effect := EffectOf(class, provider, name)
	switch was, is := Place(class, name, old), Place(class, name, value); {
	case effect != Moves || MovesServer(class, provider, name, old, value):
		return effect
	case class == Secret || was == is:
		return SignsIn
	case class == URL && !SameServer(withoutPort(was), withoutPort(is)):
		return Leads
	}
	return Works // the same server in other letters
}

// ofServer are plain options that say, beside NamesServer, which server gets the requests.
var ofServer = map[string][]string{
	anyProvider:  {"port", "region", "zone", "protocol"},
	"azureblob":  {"account", "use_emulator"}, // the emulator is on this computer
	"azurefiles": {"account", "use_emulator"},
	"koofr":      {"provider"}, // the name of the service
	"s3":         {"provider"}, // the same
	"webdav":     {"unix_socket", "vendor"},
}

// withServer are secrets that have the address of the server in them.
var withServer = []string{"sas_url", "connection_string", "access_grant"}

func namesServer(class Class, provider, name string) bool {
	return NamesServer(class, provider, name) || slices.Contains(ofServer[anyProvider], name) || slices.Contains(ofServer[provider], name) ||
		class == Secret && slices.Contains(withServer, name)
}

// MovesServer reports whether another value of an option makes the requests of a connection go to another server or over another proxy.
// What is saved must not get there before somebody has entered it again. With "" for old, it says whether an option can do that at all.
func MovesServer(class Class, provider, name, old, value string) bool {
	return namesServer(class, provider, name) && serverIn(class, name, old) != serverIn(class, name, value)
}

// serverIn returns the part of a value that names the server.
func serverIn(class Class, name, value string) string {
	switch {
	case name == "access_grant", class == File:
		return value // nobody can see which server is in it
	case name == "vendor":
		if value == "sharepoint" { // rclone sends the password to the sign-in of Microsoft then
			return value
		}
		return ""
	case name == "connection_string", name == "sas_url": // also the account and the container
		return Place(class, name, value)
	case class == URL:
		return hostIn(Place(class, name, value))
	}
	return strings.ToLower(value)
}

// whole returns an address with its scheme, which rclone adds too.
func whole(address string) string {
	if !strings.Contains(address, "://") {
		return "https://" + address
	}
	return address
}

// usualPorts are the ports that an address means if it names none.
var usualPorts = map[string]string{"https": "443", "http": "80"}

// withoutPort returns a whole address without its port, if that is the usual one.
func withoutPort(address string) string {
	address = whole(address)
	u, err := parseAddress(address)
	if err != nil || u.Port() == "" || u.Port() != usualPorts[strings.ToLower(u.Scheme)] {
		return address
	}
	u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	return u.String()
}

// hostIn returns the server of an address: how it is reached, its name and its port.
func hostIn(address string) string {
	u, err := parseAddress(address)
	if address == "" || err != nil || u.Host == "" {
		return address
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + cmp.Or(u.Port(), usualPorts[scheme])
}

// Place returns the part of a value that says where a connection leads and who signs in, without a password or a signature.
func Place(class Class, name, value string) string {
	switch {
	case class == URL:
		value, _ = SplitURL(value)
	case name == "sas_url":
		value, _, _ = strings.Cut(value, "?")
	case name == "connection_string":
		value = strings.Join(slices.DeleteFunc(strings.Split(value, ";"), func(part string) bool {
			key, _, _ := strings.Cut(part, "=")
			return strings.TrimSpace(part) == "" || strings.EqualFold(key, "AccountKey") || strings.EqualFold(key, "SharedAccessSignature")
		}), ";")
	}
	return value
}

// InPlace reports whether an option belongs to what somebody has to know about a connection before they enter a password for it: where it
// leads and who signs in. What rclone writes by itself is not among it, or a renewed value would look like another place.
func InPlace(class Class, provider, name string) bool {
	if signIn, _ := SignInOf(provider); signIn.Browser && name == "client_id" {
		return false // the new sign-in brings the one with which it was made
	}
	return WrittenBack(provider, name) == ByUser && (namesServer(class, provider, name) || SaysWhere(class, provider, name))
}

// inSignIn are options that count only from the next sign-in in the browser on.
var inSignIn = map[string][]string{
	anyProvider:     {"client_id", "client_secret"},
	"drive":         {"scope"},
	"google photos": {"read_only"},
	"hidrive":       {"scope_access", "scope_role"},
	"onedrive":      {"access_scopes", "tenant", "tenant_api_version"},
}

// NeedsSignIn reports whether another value of an option needs a new sign-in at a provider where people sign in on a page: it goes into
// the request for that, or it names another server.
func NeedsSignIn(provider, name string) bool {
	signIn, _ := SignInOf(provider)
	class := Classify(Option{Provider: provider, Name: name})
	return signIn.Browser && (slices.Contains(inSignIn[anyProvider], name) || slices.Contains(inSignIn[provider], name) || namesServer(class, provider, name))
}

// StaysHere reports whether a secret is only used on this computer, so no server ever gets it: a private key and what opens it.
func StaysHere(name string) bool { return name == "key_pem" || name == "key_file_pass" }
