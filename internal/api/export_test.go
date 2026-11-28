package api

import "time"

// SetStatusIdempotencyWait shortens how long a repeat waits for a request
// still in progress, and returns a function restoring it.
func SetStatusIdempotencyWait(wait, poll time.Duration) func() {
	oldWait, oldPoll := statusIdempotencyWait, statusIdempotencyPoll
	statusIdempotencyWait, statusIdempotencyPoll = wait, poll
	return func() { statusIdempotencyWait, statusIdempotencyPoll = oldWait, oldPoll }
}
