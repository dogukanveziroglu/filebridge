package rcl

import (
	"reflect"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	rclone "github.com/rclone/rclone/backend/s3"
)

// s3Client returns the client and the options of an s3 backend. See httpClient. rclone makes another client when it has
// found the region of the bucket.
func s3Client(f *rclone.Fs) (*s3.Client, *rclone.Options) {
	client, opt := reflect.ValueOf(f).Elem().FieldByName("c"), reflect.ValueOf(f).Elem().FieldByName("opt")
	if !client.IsValid() || client.Type() != reflect.TypeFor[*s3.Client]() || !opt.IsValid() || opt.Type() != reflect.TypeFor[rclone.Options]() {
		return nil, nil
	}
	return (*s3.Client)(client.UnsafePointer()), (*rclone.Options)(opt.Addr().UnsafePointer())
}
