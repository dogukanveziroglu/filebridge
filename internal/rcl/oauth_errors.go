package rcl

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/signin"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/auth"
	b2 "github.com/rclone/rclone/backend/b2/api"
	box "github.com/rclone/rclone/backend/box/api"
	gofile "github.com/rclone/rclone/backend/gofile/api"
	photos "github.com/rclone/rclone/backend/googlephotos/api"
	hidrive "github.com/rclone/rclone/backend/hidrive/api"
	jottacloud "github.com/rclone/rclone/backend/jottacloud/api"
	kdrive "github.com/rclone/rclone/backend/kdrive/api"
	mailru "github.com/rclone/rclone/backend/mailru/api"
	onedrive "github.com/rclone/rclone/backend/onedrive/api"
	"github.com/rclone/rclone/backend/opendrive"
	pcloud "github.com/rclone/rclone/backend/pcloud/api"
	pikpak "github.com/rclone/rclone/backend/pikpak/api"
	premiumizeme "github.com/rclone/rclone/backend/premiumizeme/api"
	sharefile "github.com/rclone/rclone/backend/sharefile/api"
	ulozto "github.com/rclone/rclone/backend/ulozto/api"
	yandex "github.com/rclone/rclone/backend/yandex/api"
	"github.com/rclone/rclone/fs/config"
	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
)

// notRenewed is how errors of rclone begin when it has no token (lib/oauthutil/oauthutil.go, backend/iclouddrive, internxt and
// sugarsync), and renewalAdvice is what stands in them if a sign-in cannot be renewed any more. rclone makes a new error without the
// one of the token server in it, so there is no type to look for.
var (
	notRenewed = []string{
		"couldn't fetch token: ", "token expired and there's no refresh token", "empty token found", "missing icloud trust token",
		"account requires 2FA", "mnemonic is required", "failed to get token", "no refresh token found",
	}
	renewalAdvice = []string{
		"rclone config reconnect",
		"if you're using your own client id/secret, make sure they're properly set up",
	}
)

// noToken is how errors of the library for tokens begin.
var noToken = []string{"oauth2: cannot ", "couldn't fetch token: oauth2: cannot ", "oauth2: server response missing access_token"}

// unreadable is what rclone writes there if the answer is not in the form of a token server, such as the page of a proxy.
const unreadable = "(can't decode error info)"

var renewalReason = regexp.MustCompile(`^couldn't fetch token: ([^:]+): `)

// numbersAsReason are the providers whose token servers give a number as the reason. rclone reads only a text there, and calls
// the answer unreadable. Without this, transfers would wait for the server, and nobody would hear that the sign-in has ended.
var numbersAsReason = []string{"huaweidrive"}

// oauthError returns an error about the sign-in at an online service in our own words, or nil if err is about something
// else. The advice of rclone names a command that does not work here. openings are those that the work has used, if known.
//
// After remote_auth_failed, transfers wait until the user has signed in again. So that code needs a clear refusal. All else that
// a token server says is remote_unreachable, after which they try again.
func oauthError(err error, openings ...*opening) error {
	var refused *oauth2.RetrieveError
	ended := said(err, notRenewed...)
	switch {
	case errors.As(err, &refused):
		return refusedByServer(err, refused, openings)
	case slices.ContainsFunc(renewalAdvice, func(advice string) bool { return strings.Contains(ended, advice) }):
		reason := ""
		if found := renewalReason.FindStringSubmatch(ended); found != nil {
			reason = found[1]
		}
		if signin.IsBusy(reason) {
			return tokenServerDown(err, reason)
		} else if strings.Contains(ended, unreadable) && !anyProvider(openings, func(p string) bool { return slices.Contains(numbersAsReason, p) }) {
			return tokenServerDown(err, "nobody can read its answer")
		}
		return signInEnded(err, reason, signInAgain, openings)
	case said(err, noToken...) != "": // there was no answer, or none with a token
		return tokenServerDown(err, said(err, noToken...))
	case said(err, "google: could not find default credentials") != "":
		return wire.Errorf(wire.CodeRemoteAuthFailed, "%w", reworded{err, "nobody has signed in to this connection yet, and this computer has no credentials for Google of its own; sign in"})
	case said(err, "trust token expired, please reauth") != "": // iCloud
		return signInEnded(err, "", signInAgain+", which Apple asks for every 30 days", openings)
	case errors.As(err, new(*json.SyntaxError)) && slices.ContainsFunc(openings, (*opening).hasToken) && anyProvider(openings, hasPage):
		// Dropbox also says in plain text that there are too many requests, and its library loses that. Without a token, it can be about
		// the key of a service account.
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", reworded{err, "the service has sent an answer that is not in its form; it has no time at the moment, or a page of the network is in the way, such as the one of a hotel"})
	case hasNoCaptcha(err):
		return wire.Errorf(wire.CodeRemoteUnreachable, "%w", err)
	case refusesPassword(err):
		return signInEnded(err, "", withPassword, openings)
	case refusesToken(err), endsICloud(err) && anyProvider(openings, func(p string) bool { return p == "iclouddrive" }):
		advice := "; sign in again"
		if !canSignIn(openings) {
			advice = onlyPassword
		}
		return wire.Errorf(wire.CodeRemoteAuthFailed, "%w", reworded{err, "the service refuses the sign-in of this connection" + advice + ": " + err.Error()})
	}
	return nil
}

// refusedByServer explains an answer of a token server that rclone passes on.
func refusedByServer(err error, refused *oauth2.RetrieveError, openings []*opening) error {
	status := 0
	if refused.Response != nil {
		status = refused.Response.StatusCode
	}
	reason, isClear := signin.Refusal(refused)
	switch {
	case isClear && status == http.StatusOK: // Zoho
		return signInEnded(err, reason, signInAgain, openings)
	case isClear:
		// If this were about a refresh token, rclone would have written its advice in place of the answer.
		return signInEnded(err, reason, withPassword, openings)
	case reason != "":
		return tokenServerDown(err, reason)
	}
	return tokenServerDown(err, strings.TrimSpace(fmt.Sprintf("%d %s", status, http.StatusText(status))))
}

func tokenServerDown(err error, why string) error {
	return wire.Errorf(wire.CodeRemoteUnreachable, "%w", reworded{err, "the sign-in server of the service does not work at the moment (" + why + ")"})
}

const (
	signInAgain = " any more; sign in again"
	// withPassword is for connections that sign in with a password or a key, and perhaps in no browser at all.
	withPassword = onlyPassword + ", or sign in again"
	onlyPassword = "; enter its password or key again"
)

// signInEnded says that the user has to do something. reason is the code of the token server, or "".
func signInEnded(err error, reason, advice string, openings []*opening) error {
	if !canSignIn(openings) {
		advice = onlyPassword
	}
	text := "the service does not accept the sign-in of this connection" + advice
	var answer *oauth2.RetrieveError
	isAccount := errors.As(err, &answer) && answer.ErrorCode == "" // a service account, which has no client id
	isClient := signin.RefusesClient(reason) && !isAccount && (len(openings) == 0 || anyProvider(openings, hasPage))
	if isClient {
		text = "the service does not accept the client id of this connection, or its secret, any more; sign in again with a client id of your own or with a new secret"
	}
	if reason != "" {
		text += " (" + reason + ")"
	}
	ended := wire.Errorf(wire.CodeRemoteAuthFailed, "%w", reworded{err, text})
	if isClient {
		return ended.WithField(config.ConfigClientID)
	}
	return ended
}

// canSignIn reports whether a sign-in can help, which is so if nobody knows the provider.
func canSignIn(openings []*opening) bool {
	return len(openings) == 0 || anyProvider(openings, func(p string) bool { _, ok := policy.SignInOf(p); return ok })
}

// hasPage reports whether people sign in to a provider on a page in the browser, with a client id.
func hasPage(provider string) bool {
	in, _ := policy.SignInOf(provider)
	return in.Browser
}

// reworded is an error with a text for people.
type reworded struct {
	error
	text string
}

func (r reworded) Error() string { return r.text }

func (r reworded) Unwrap() error { return r.error }

// refusesToken reports whether a service has refused a token that should not be old yet. Each service has its own way to say
// that. rclone asks for a new token only if the answer calls the old one expired.
func refusesToken(err error) bool {
	const refused = http.StatusUnauthorized
	if e := (*onedrive.Error)(nil); errors.As(err, &e) {
		return e.ErrorInfo.Code == "InvalidAuthenticationToken" || e.ErrorInfo.Code == "unauthenticated"
	}
	if e := (*googleapi.Error)(nil); errors.As(err, &e) {
		return e.Code == refused
	}
	if e := (*photos.Error)(nil); errors.As(err, &e) {
		return e.Details.Code == refused
	}
	if e := (*box.Error)(nil); errors.As(err, &e) {
		return e.Status == refused
	}
	if e := (*pcloud.Error)(nil); errors.As(err, &e) {
		// "Log in required", "Log in failed" and "Invalid 'access_token' provided"
		return slices.Contains([]int{refused, 1000, 2000, 2094}, e.Result)
	}
	if e := (*yandex.ErrorResponse)(nil); errors.As(err, &e) {
		return e.StatusCode == refused
	}
	if e := (*jottacloud.Error)(nil); errors.As(err, &e) {
		return e.StatusCode == refused
	}
	if e := (*hidrive.Error)(nil); errors.As(err, &e) {
		return e.Code.String() == "401"
	}
	if e := (*sharefile.Error)(nil); errors.As(err, &e) {
		return e.Code == "401" || strings.EqualFold(e.Code, "Unauthorized")
	}
	if e := (*kdrive.ResultStatus)(nil); errors.As(err, &e) {
		return e.ErrorDetail.Result == "not_authorized" || strings.HasPrefix(e.ErrorDetail.Result, "401 ")
	}
	if e := (*premiumizeme.Response)(nil); errors.As(err, &e) {
		return e.Message == "Not logged in." || strings.HasPrefix(e.Status, "401 ")
	}
	if e := (*pikpak.Error)(nil); errors.As(err, &e) {
		return e.Reason == "unauthenticated" || e.Code == refused
	}
	if e := (auth.AuthAPIError{}); errors.As(err, &e) { // Dropbox
		return strings.HasPrefix(e.ErrorSummary, "invalid_access_token/") || strings.HasPrefix(e.ErrorSummary, "expired_access_token/")
	}
	// put.io has a type that nobody else can see. Zoho has none, and says 401 with R008 about a folder that is gone.
	return said(err, "unexpected status code (401) response while doing ") != "" ||
		said(err, "HTTP error 401 (") != "" && !strings.Contains(said(err, "HTTP error 401 ("), "R008")
}

// hasNoCaptcha reports whether PikPak has not given the captcha that every request needs, because there was no answer or it has no time.
// rclone puts only the text of the error behind these words.
func hasNoCaptcha(err error) bool {
	const before = "couldn't get captcha token: failed to retrieve captcha token from api: "
	why, found := strings.CutPrefix(said(err, before), before)
	answer := captchaError.FindStringSubmatch(why)
	return found && (answer == nil || isBusyStatus(answer[1]))
}

// captchaError is how an answer of PikPak looks in a text. The reason can be the status of the answer.
var captchaError = regexp.MustCompile(`^Error "(?:[^"\\]|\\.)*" \((\d+)\)`)

// refusesPassword reports whether a service has refused a user name and a password that rclone sends without a token server.
func refusesPassword(err error) bool {
	if e := (*pikpak.Error)(nil); errors.As(err, &e) {
		return e.Reason == "invalid_account_or_password"
	}
	return said(err, "sign in failed: incorrect username or password", "sign in failed: 401 ") != "" // iCloud
}

// isBusy reports whether an online service has no time now, or gets too many requests. Each says that in its own way.
func isBusy(err error) bool {
	wait := func(status int) bool {
		return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
	}
	if e := (*googleapi.Error)(nil); errors.As(err, &e) {
		return wait(e.Code) || e.Code == http.StatusForbidden && slices.ContainsFunc(e.Errors, func(item googleapi.ErrorItem) bool {
			return item.Reason == "rateLimitExceeded" || item.Reason == "userRateLimitExceeded"
		})
	}
	if e := (*photos.Error)(nil); errors.As(err, &e) {
		return wait(e.Details.Code)
	}
	if e := (*onedrive.Error)(nil); errors.As(err, &e) {
		return isBusyStatus(e.ErrorInfo.Code) || slices.Contains([]string{"activitylimitreached", "toomanyrequests", "servicenotavailable", "serviceunavailable"}, strings.ToLower(e.ErrorInfo.Code))
	}
	if e := (*box.Error)(nil); errors.As(err, &e) {
		return wait(e.Status)
	}
	if e := (*pcloud.Error)(nil); errors.As(err, &e) {
		return wait(e.Result) || e.Result/1000 == 4 // "Too many login tries", "Internal upload error"
	}
	if e := (*yandex.ErrorResponse)(nil); errors.As(err, &e) {
		return wait(e.StatusCode)
	}
	if e := (*jottacloud.Error)(nil); errors.As(err, &e) {
		return wait(e.StatusCode)
	}
	if e := (*hidrive.Error)(nil); errors.As(err, &e) {
		return isBusyStatus(e.Code.String())
	}
	if e := (*sharefile.Error)(nil); errors.As(err, &e) {
		return isBusyStatus(e.Code) || isBusyStatus(e.Reason) // the first can be a name in place of the number
	}
	if e := (*kdrive.ResultStatus)(nil); errors.As(err, &e) {
		return e.ErrorDetail.Result == "too_many_requests" || isBusyStatus(e.ErrorDetail.Result)
	}
	if e := (*premiumizeme.Response)(nil); errors.As(err, &e) {
		return isBusyStatus(e.Status)
	}
	if e := (*pikpak.Error)(nil); errors.As(err, &e) {
		return wait(e.Code)
	}
	if e := (*mailru.ServerErrorResponse)(nil); errors.As(err, &e) {
		return wait(e.Status)
	}
	if errors.As(err, new(auth.RateLimitAPIError)) || errors.As(err, new(auth.ServerError)) { // Dropbox; the second has lost its number
		return true
	}
	if e := (gofile.Error{}); errors.As(err, &e) {
		return e.Status == "error-rateLimit" || isBusyStatus(e.Status)
	}
	if e := (*opendrive.Error)(nil); errors.As(err, &e) {
		return wait(e.Info.Code)
	}
	if e := (*b2.Error)(nil); errors.As(err, &e) {
		return wait(e.Status)
	}
	if e := (*ulozto.Error)(nil); errors.As(err, &e) {
		return wait(e.StatusCode)
	}
	// put.io, and all that leave the answer to the library of rclone
	return said(err, "HTTP error 429 (", "HTTP error 503 (", "unexpected status code (429) response while doing ",
		"unexpected status code (503) response while doing ",
		"sign in failed: 429 ", "sign in failed: 503 ", "repair/complete returned 429 ", "repair/complete returned 503 ") != "" // iCloud
}

// isBusyStatus reports whether a text begins with the number of an answer that says so.
func isBusyStatus(text string) bool {
	return strings.HasPrefix(text, "429") || strings.HasPrefix(text, "503")
}
