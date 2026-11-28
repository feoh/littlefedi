package webui

// Fork: idempotent web composer submissions. The composer form carries a
// random compose_token, new each time a composer is rendered. The first
// submission with a token claims it; a repeat (Post pressed again after a
// network error, when the first attempt may well have gone through) gets the
// first attempt's redirect instead of a second post.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

var (
	// composeSubmissionWait is how long a repeat waits for an attempt that is
	// still running before telling the user to check back.
	composeSubmissionWait = 15 * time.Second
	composeSubmissionPoll = 250 * time.Millisecond
	// composeSubmissionStale is when a claim that never finished counts as
	// abandoned (its process died), so a retry may take it over. Longer than
	// the server's 60 s write timeout.
	composeSubmissionStale = 2 * time.Minute
)

var composeTokenPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// newComposeToken returns a fresh token for a rendered composer.
func newComposeToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// composeFingerprint summarises a composer submission. A browser can submit a
// token twice for different posts (a page restored from history after
// posting), and that must post rather than replay the earlier result.
func composeFingerprint(r *http.Request, statusSource string) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			fmt.Fprintf(h, "%d:%s;", len(p), p)
		}
	}
	write(statusSource)
	for _, field := range []string{"spoiler_text", "visibility", "in_reply_to_id", "redraft_status_id", "quoted_status_id", "scheduled_at", "is_blog_post"} {
		write(field, r.FormValue(field))
	}
	for _, field := range []string{"media_ids", "poll_options"} {
		write(field)
		write(r.Form[field]...)
	}
	if r.MultipartForm != nil {
		fields := make([]string, 0, len(r.MultipartForm.File))
		for field := range r.MultipartForm.File {
			fields = append(fields, field)
		}
		sort.Strings(fields)
		for _, field := range fields {
			for _, f := range r.MultipartForm.File[field] {
				write(field, f.Filename, fmt.Sprint(f.Size))
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// composeClaim is a claimed submission. A nil claim (no token, or a token
// reused for a different post) keeps the composer's original behaviour.
type composeClaim struct {
	h         *Handler
	accountID string
	token     string
	finished  bool
}

// claimComposeSubmission claims the request's compose token. When handled is
// true the response has been written: a redirect to the earlier attempt's
// result, or an error.
func (h *Handler) claimComposeSubmission(w http.ResponseWriter, r *http.Request, account *models.Account, statusSource string) (claim *composeClaim, handled bool) {
	token := strings.TrimSpace(r.FormValue("compose_token"))
	if !composeTokenPattern.MatchString(token) {
		return nil, false
	}
	fingerprint := composeFingerprint(r, statusSource)
	deadline := time.Now().Add(composeSubmissionWait)
	for {
		now := time.Now().UTC()
		claimed, existing, err := h.store.ClaimComposeSubmission(r.Context(), &models.ComposeSubmission{
			AccountID: account.ID, Token: token, Fingerprint: fingerprint, CreatedAt: now,
		}, now.Add(-composeSubmissionStale))
		switch {
		case err != nil:
			slog.Error("webui: claim compose submission", "error", err)
			http.Error(w, "Error creating status", http.StatusInternalServerError)
			return nil, true
		case claimed:
			return &composeClaim{h: h, accountID: account.ID, token: token}, false
		case existing.Fingerprint != fingerprint:
			slog.Warn("webui: compose token reused for a different post; posting it without retry protection")
			return nil, false
		case existing.Location != "":
			http.Redirect(w, r, existing.Location, http.StatusSeeOther)
			return nil, true
		}
		// The first attempt is still running. Wait for its result.
		if time.Now().After(deadline) {
			http.Error(w, "This post is still being sent. Wait a moment, then reload the page to see whether it was posted.", http.StatusConflict)
			return nil, true
		}
		select {
		case <-r.Context().Done():
			return nil, true
		case <-time.After(composeSubmissionPoll):
		}
	}
}

// finish records the successful result and redirects to it. It is recorded
// even when the client has gone away, since that is exactly when a retry
// will follow.
func (c *composeClaim) finish(w http.ResponseWriter, r *http.Request, location string, code int) {
	if c != nil {
		c.finished = true
		if err := c.h.store.CompleteComposeSubmission(context.WithoutCancel(r.Context()), c.accountID, c.token, location); err != nil {
			// Leaving the claim pending makes a retry wait and then report
			// that the post is still being sent, rather than post it twice.
			slog.Error("webui: record compose submission", "error", err)
		}
	}
	http.Redirect(w, r, location, code)
}

// release frees a claim whose request failed before posting, so the user can
// press Post again. Deferred right after claiming; a no-op after finish.
func (c *composeClaim) release(ctx context.Context) {
	if c == nil || c.finished {
		return
	}
	if err := c.h.store.ReleaseComposeSubmission(context.WithoutCancel(ctx), c.accountID, c.token); err != nil {
		slog.Error("webui: release compose submission", "error", err)
	}
}
