package api

// Fork: Mastodon's Idempotency-Key header on POST /api/v1/statuses. Clients
// send a fresh key per post and resend it when they retry, and Mastodon
// answers a repeat with the post the first request made. Keys share the
// compose_submissions table (fork migration 9003) with the web composer's
// tokens, under an "api:" prefix, and are kept for a day.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

var (
	// statusIdempotencyWait is how long a repeat waits for a request with the
	// same key that is still running.
	statusIdempotencyWait = 15 * time.Second
	statusIdempotencyPoll = 250 * time.Millisecond
	// statusIdempotencyStale is when a claim that never finished counts as
	// abandoned, so a retry may take it over.
	statusIdempotencyStale = 2 * time.Minute
)

const (
	// Like Mastodon, the key alone identifies the post: a repeat is answered
	// with the first result whatever its body says. Every API claim therefore
	// shares one fingerprint.
	statusIdempotencyFingerprint = "api"
	idempotentStatusPrefix       = "status:"
	idempotentScheduledPrefix    = "scheduled:"
)

type statusIdempotency struct {
	h         *Handler
	accountID string
	token     string
	finished  bool
}

// claimStatusIdempotency claims the request's Idempotency-Key. With no key it
// returns nil and the post goes ahead as before. When handled is true the
// response has been written: the first request's result, or an error.
func (h *Handler) claimStatusIdempotency(w http.ResponseWriter, r *http.Request, account *models.Account) (claim *statusIdempotency, handled bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return nil, false
	}
	sum := sha256.Sum256([]byte(key))
	token := "api:" + hex.EncodeToString(sum[:])
	deadline := time.Now().Add(statusIdempotencyWait)
	for {
		now := time.Now().UTC()
		claimed, existing, err := h.store.ClaimComposeSubmission(r.Context(), &models.ComposeSubmission{
			AccountID: account.ID, Token: token, Fingerprint: statusIdempotencyFingerprint, CreatedAt: now,
		}, now.Add(-statusIdempotencyStale))
		switch {
		case err != nil:
			slog.Error("api: claim idempotency key", "error", err)
			writeAPIError(w, http.StatusInternalServerError, "error creating status")
			return nil, true
		case claimed:
			return &statusIdempotency{h: h, accountID: account.ID, token: token}, false
		case existing.Location != "":
			h.replayIdempotentStatus(w, r, account, existing.Location)
			return nil, true
		}
		if time.Now().After(deadline) {
			writeAPIError(w, http.StatusConflict, "a request with this Idempotency-Key is still being processed")
			return nil, true
		}
		select {
		case <-r.Context().Done():
			return nil, true
		case <-time.After(statusIdempotencyPoll):
		}
	}
}

// replayIdempotentStatus answers a repeat with what the first request made,
// as it is now. A post deleted since is not posted again: like Mastodon, the
// repeat gets a 404.
func (h *Handler) replayIdempotentStatus(w http.ResponseWriter, r *http.Request, account *models.Account, location string) {
	if id, ok := strings.CutPrefix(location, idempotentScheduledPrefix); ok {
		scheduled, err := h.store.GetScheduledStatus(r.Context(), id, account.ID)
		if err != nil || scheduled == nil {
			writeAPIError(w, http.StatusNotFound, "Record not found")
			return
		}
		writeAPIJSON(w, http.StatusOK, h.scheduledStatusEntity(scheduled))
		return
	}
	id, _ := strings.CutPrefix(location, idempotentStatusPrefix)
	status, err := h.store.GetStatus(r.Context(), id)
	if err != nil || status == nil || status.AccountID != account.ID {
		writeAPIError(w, http.StatusNotFound, "Record not found")
		return
	}
	h.app.EnrichStatus(r.Context(), status, account)
	writeAPIJSON(w, http.StatusOK, h.statusToMastodon(status, account))
}

// finish records what the request made. It is recorded even when the client
// has gone away, since that is exactly when a retry follows.
func (c *statusIdempotency) finish(ctx context.Context, location string) {
	if c == nil {
		return
	}
	c.finished = true
	if err := c.h.store.CompleteComposeSubmission(context.WithoutCancel(ctx), c.accountID, c.token, location); err != nil {
		// Left pending, a retry waits and then gets a 409 rather than a
		// second post.
		slog.Error("api: record idempotency key", "error", err)
	}
}

// release frees the key of a request that failed before posting, so a retry
// can post. Deferred right after claiming; a no-op after finish.
func (c *statusIdempotency) release(ctx context.Context) {
	if c == nil || c.finished {
		return
	}
	if err := c.h.store.ReleaseComposeSubmission(context.WithoutCancel(ctx), c.accountID, c.token); err != nil {
		slog.Error("api: release idempotency key", "error", err)
	}
}
