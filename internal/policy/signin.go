package policy

import (
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// CheckSignInServer refuses a sign-in server that would get a password, a code or a token without encryption. name is the
// option that the address comes from, or what the address is for. The address must be whole: rclone and the browser use it as
// it is.
func CheckSignInServer(name, address string) error {
	if !strings.Contains(address, "://") {
		return wire.Errorf(wire.CodeOptionInvalid, "%s must be a whole address that begins with https://", name).WithField(name)
	}
	return checkAddress(name, address)
}

// SignIn says what people get from an online service that asks them something before a connection works.
type SignIn struct {
	// Option holds it. Nobody can type that.
	Option string
	// Browser is set if they sign in on a page of the service. All others only ask questions.
	Browser bool
}

var onItsPage = SignIn{Option: "token", Browser: true}

// signIns has every provider that asks something, as ui/src/engine/signin.ts. Mail.ru is none of them: it has a token and an
// address for a sign-in too, but takes a password.
var signIns = map[string]SignIn{
	"box":                  onItsPage,
	"drive":                onItsPage,
	"dropbox":              onItsPage,
	"google cloud storage": onItsPage,
	"google photos":        onItsPage,
	"hidrive":              onItsPage,
	"huaweidrive":          onItsPage,
	"jottacloud":           onItsPage,
	"kdrive":               onItsPage,
	"onedrive":             onItsPage,
	"pcloud":               onItsPage,
	"premiumizeme":         onItsPage,
	"putio":                onItsPage,
	"sharefile":            onItsPage,
	"yandex":               onItsPage,
	"zoho":                 onItsPage,

	"iclouddrive": {Option: "trust_token"},
	"internxt":    {Option: "token"},
	"pikpak":      {Option: "token"},
	"seafile":     {Option: "auth_token"}, // only with a second factor
	"sugarsync":   {Option: "refresh_token"},
}

// SignInOf returns what a sign-in at a provider gives. ok is false if the provider asks nothing.
func SignInOf(provider string) (s SignIn, ok bool) {
	s, ok = signIns[provider]
	return s, ok
}

// SignsInOtherwise reports whether a connection can do without a token and a password.
func SignsInOtherwise(options map[string]string) bool {
	for _, name := range []string{"access_token", "api_key", "box_config_file", "service_account_credentials", "service_account_file"} {
		if options[name] != "" {
			return true
		}
	}
	return isOn(options["anonymous"]) || isOn(options["client_credentials"]) || isOn(options["env_auth"])
}
