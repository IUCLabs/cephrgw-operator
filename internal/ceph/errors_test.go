package ceph

import (
	"errors"
	"fmt"
	"testing"
)

func TestStableMessage(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"admin status error",
			"BucketAlreadyExists tx000005d7f3a2b1c0e8a4d-006b29e55a-edcee3-syd1 edcee3-syd1-au",
			"BucketAlreadyExists edcee3-syd1-au"},
		{"s3 sdk error",
			"operation error S3: PutBucketPolicy, https response error StatusCode: 403, RequestID: tx00000000000000000002a-006b29e55a-edcee3-syd1, HostID: edcee3-syd1-au, api error AccessDenied: Access Denied",
			"operation error S3: PutBucketPolicy, https response error StatusCode: 403, api error AccessDenied: Access Denied"},
		{"plain error untouched", "user u has no S3 keys", "user u has no S3 keys"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StableMessage(errors.New(tc.in)); got != tc.want {
				t.Errorf("StableMessage=%q want %q", got, tc.want)
			}
		})
	}
	if StableMessage(nil) != "" {
		t.Error("nil error should render empty")
	}
}

func TestStableMessageIgnoresTxID(t *testing.T) {
	a := StableMessage(fmt.Errorf("BucketAlreadyExists tx%021x-006b29e55a-edcee3-syd1 edcee3-syd1-au", 1))
	b := StableMessage(fmt.Errorf("BucketAlreadyExists tx%021x-006b29e56b-edcee3-syd1 edcee3-syd1-au", 99))
	if a != b {
		t.Errorf("messages differ across retries: %q vs %q", a, b)
	}
}

func TestUserOwnsBucketsErrorUnwraps(t *testing.T) {
	cause := errors.New("BucketAlreadyExists")
	err := error(&UserOwnsBucketsError{UID: "u", Buckets: []string{"a", "b"}, Cause: cause})
	if !errors.Is(err, cause) {
		t.Error("UserOwnsBucketsError should unwrap to its cause")
	}
	if want := `RGW user "u" still owns 2 bucket(s): a, b; delete or relink them before the user can be removed`; err.Error() != want {
		t.Errorf("Error()=%q want %q", err.Error(), want)
	}
}
