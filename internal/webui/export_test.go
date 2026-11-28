package webui

import (
	"net/http"
	"net/url"
	"time"
)

// SetComposeSubmissionTimings shortens the retry waits for a test and returns
// a function restoring them.
func SetComposeSubmissionTimings(wait, poll time.Duration) func() {
	oldWait, oldPoll := composeSubmissionWait, composeSubmissionPoll
	composeSubmissionWait, composeSubmissionPoll = wait, poll
	return func() { composeSubmissionWait, composeSubmissionPoll = oldWait, oldPoll }
}

// ComposeFingerprint is the fingerprint ComposeStatus computes for a
// url-encoded composer form.
func ComposeFingerprint(form url.Values) string {
	return composeFingerprint(&http.Request{Form: form}, form.Get("status"))
}
