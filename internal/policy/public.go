package policy

import "slices"

// private has every option that says who can read what is uploaded, with the values that let in nobody but the owner and those whom the
// owner has chosen. A test compares it with the options of rclone.
var private = map[string]map[string][]string{
	"azureblob": {"public_access": {""}},
	"google cloud storage": {
		"object_acl": {"", "private", "projectPrivate", "bucketOwnerRead", "bucketOwnerFullControl"},
		"bucket_acl": {"", "private", "projectPrivate"},
	},
	"s3": {
		"acl":        {"", "default", "private", "bucket-owner-read", "bucket-owner-full-control"},
		"bucket_acl": {"", "private"},
	},
}

// MakesPublic reports whether everybody can read what is uploaded with this value of an option. That is so for every value that is not
// known to be private, because these options take any text.
func MakesPublic(provider, name, value string) bool {
	known := private[provider][name]
	return known != nil && !slices.Contains(known, value)
}
