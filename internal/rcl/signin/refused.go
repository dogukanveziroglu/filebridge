package signin

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"golang.org/x/oauth2"
)

// clientErrors are the answers of a token server that refuses the client id or its secret, and not the user.
var clientErrors = []string{"invalid_client", "unauthorized_client", "deleted_client", "disabled_client"}

// RefusesClient reports whether a reason of a token server is about the client id.
func RefusesClient(reason string) bool { return slices.Contains(clientErrors, reason) }

// notNow are the answers of a token server that say nothing about the sign-in. The same request can work later. The last one is
// what Zoho says after too many requests.
var notNow = []string{"temporarily_unavailable", "server_error", "slow_down", "Access Denied"}

// tooMany is how others say the same in words: Zoho, and pCloud after too many tries from one address.
var tooMany = regexp.MustCompile(`(?i)too many (?:requests|login tries)`)

// IsBusy reports whether a reason of a token server says nothing about the sign-in. The page of the service has the same ones.
func IsBusy(reason string) bool { return slices.Contains(notNow, reason) }

// Refusal returns the reason of a token server, or "" if it gives none. isClear is true if it refuses what somebody has given
// it. All other answers can come from a server in trouble, or from a proxy or a filter in the network, and say nothing about the
// sign-in.
func Refusal(answer *oauth2.RetrieveError) (reason string, isClear bool) {
	reason = answer.ErrorCode
	saysSomething := reason != ""
	if !saysSomething { // the library does not look for it after it has sent the key of a service account
		var body map[string]any
		_ = json.Unmarshal(answer.Body, &body) // what is no object says nothing, and an empty one does not either
		saysSomething = len(body) > 0
		switch e := body["error"].(type) {
		case string:
			reason = e
		case float64: // Huawei
			reason = strconv.FormatFloat(e, 'f', -1, 64)
		}
	}
	isBusy := IsBusy(reason) || tooMany.Match(answer.Body)
	return reason, saysSomething && !isBusy && answer.Response != nil &&
		slices.Contains([]int{http.StatusOK, http.StatusBadRequest, http.StatusUnauthorized}, answer.Response.StatusCode)
}
