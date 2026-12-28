package redact

import (
	"regexp"
	"slices"
	"strings"
)

// keysInAddresses finds the keys in addresses. Services give out addresses with which everybody can read or write a file for hours,
// without a sign-in. The error of a lost connection repeats the whole address, and nobody could have told the Redactor about it before.
// The group of each expression is what has to go.
var keysInAddresses = []*regexp.Regexp{
	// Behind a question mark it can be anything, such as "tempauth" of SharePoint or "X-Amz-Signature". In quotes there can be a space, and
	// a quotation mark with a backslash, unless the first one has a backslash too.
	regexp.MustCompile(`(?i)(?:^|[^\\])"https?://[^"?]*\?((?:\\.|[^"\\])+)`),
	regexp.MustCompile(`(?i)\\"https?://[^"?]*\?([^"]+)`),
	regexp.MustCompile(`(?i)https?://[^\s"?]*\?([^\s"<>]+)`),
	// These services have it in the path: uploads to OneDrive, downloads from Box, pCloud, 1Fichier, Google Photos, Mega, Premiumize.me
	// and Uloz.to, and both at Yandex.
	regexp.MustCompile(`(?i)https?://(?:[\w-]+\.)*(?:1drv\.com|api\.onedrive\.com|boxcloud\.com|pcloud\.com|1fichier\.com|googleusercontent\.com|mega\.co\.nz|` +
		`energycdn\.com|uloz\.to|disk\.yandex\.(?:ru|com|net)|storage\.yandex\.net)(?::\d+)?/([^\s"?<>]+)`),
	// OpenDrive has its session there in every request.
	regexp.MustCompile(`(?i)https?://[\w.-]*\bopendrive\.com/[^\s"?]*\.json/([^\s"?<>]+)`),
	// Servers that people run themselves can have any name: Seafile, Quatrix, and the direct links of FileLu.
	regexp.MustCompile(`(?i)https?://[^\s"?]*/(?:seafhttp/[\w-]+|files|upload-api|update-api)/([\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12})`),
	regexp.MustCompile(`(?i)https?://[^\s"?]*/(?:file/download|upload/chunked)/([^\s"?<>]+)`),
	regexp.MustCompile(`(?i)https?://[^\s"?/]+/d/(\w{30,})`),
}

// keysAnywhere finds those that say themselves what they are.
var keysAnywhere = []*regexp.Regexp{
	// A token with its purpose in it (JWT), as in the addresses for uploads to ownCloud.
	regexp.MustCompile(`\b(eyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]*)`),
	// The log of rclone.
	regexp.MustCompile(`OpenDrive session with ID: (\S+)`),
}

// findUnknown returns the keys in s that nobody has registered.
func findUnknown(s string) (found []span) {
	expressions := keysAnywhere
	if strings.Contains(s, "://") {
		expressions = slices.Concat(expressions, keysInAddresses)
	}
	for _, key := range expressions {
		for _, at := range key.FindAllStringSubmatchIndex(s, -1) {
			found = append(found, span{at[2], at[3]})
		}
	}
	return found
}
