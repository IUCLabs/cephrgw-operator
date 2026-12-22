package ceph

import (
	"fmt"
	"regexp"
	"strings"
)

// UserOwnsBucketsError reports that RGW refused to remove a user because it
// still owns buckets. It does not resolve itself, so callers should surface it
// and back off rather than retry hot.
type UserOwnsBucketsError struct {
	UID     string
	Buckets []string
	Cause   error
}

func (e *UserOwnsBucketsError) Error() string {
	return fmt.Sprintf("RGW user %q still owns %d bucket(s): %s; delete or relink them before the user can be removed",
		e.UID, len(e.Buckets), strings.Join(e.Buckets, ", "))
}

func (e *UserOwnsBucketsError) Unwrap() error { return e.Cause }

var (
	rgwTxID       = regexp.MustCompile(`\btx[0-9a-f]{8,}-[0-9a-f]+-[0-9a-z]+-[A-Za-z0-9._-]+`)
	requestIDKV   = regexp.MustCompile(`(?i)\b(RequestID|HostID):\s*[^,\s]*,?`)
	runsOfSpaces  = regexp.MustCompile(`\s{2,}`)
	trailingPunct = regexp.MustCompile(`[\s,]+$`)
)

// StableMessage renders err without the per-request identifiers RGW and the S3
// SDK embed (transaction/request ids), so the text is identical across retries
// of the same failure.
func StableMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := requestIDKV.ReplaceAllString(err.Error(), "")
	msg = rgwTxID.ReplaceAllString(msg, "")
	msg = runsOfSpaces.ReplaceAllString(msg, " ")
	return strings.TrimSpace(trailingPunct.ReplaceAllString(msg, ""))
}
