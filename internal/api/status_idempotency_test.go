package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/api"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/testutil"
)

// postStatus creates a status as user with an optional Idempotency-Key and
// returns the response code and decoded body.
func (f *fixture) postStatus(t *testing.T, user, key string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/statuses", bytes.NewReader(b))
	req.Host = testutil.Domain
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.tokens[user])
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (f *fixture) countStatuses(t *testing.T, user string) int {
	t.Helper()
	statuses, err := f.store.GetAccountStatuses(context.Background(), f.ids[user], f.ids[user], nil, nil, nil, 40, false, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return len(statuses)
}

func TestStatusIdempotencyKeyPostsOnce(t *testing.T) {
	f := newFixture(t)
	code, first := f.postStatus(t, "alice", "key-1", map[string]any{"status": "Posted over a flaky network"})
	if code != http.StatusOK {
		t.Fatalf("first post = %d", code)
	}
	// Like Mastodon, the key alone decides: a resend gets the first post,
	// even if its body differs.
	code, second := f.postStatus(t, "alice", "key-1", map[string]any{"status": "Posted over a flaky network, edited"})
	if code != http.StatusOK || second["id"] != first["id"] || second["content"] != first["content"] {
		t.Fatalf("repeat = %d %v, want the first status %v", code, second["id"], first["id"])
	}
	if n := f.countStatuses(t, "alice"); n != 1 {
		t.Fatalf("%d statuses after a repeat, want 1", n)
	}

	// A new key, no key, and another account's identical key all post.
	if code, other := f.postStatus(t, "alice", "key-2", map[string]any{"status": "Second post"}); code != http.StatusOK || other["id"] == first["id"] {
		t.Fatalf("new key = %d %v", code, other["id"])
	}
	f.postStatus(t, "alice", "", map[string]any{"status": "Third post"})
	f.postStatus(t, "alice", "", map[string]any{"status": "Third post"})
	if n := f.countStatuses(t, "alice"); n != 4 {
		t.Fatalf("%d statuses, want 4", n)
	}
	if code, bobs := f.postStatus(t, "bob", "key-1", map[string]any{"status": "Bob's post"}); code != http.StatusOK || bobs["id"] == first["id"] {
		t.Fatalf("bob with alice's key = %d %v", code, bobs["id"])
	}

	// A post deleted since is not posted again.
	if code := f.call(t, "alice", http.MethodDelete, "/api/v1/statuses/"+first["id"].(string), nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := f.postStatus(t, "alice", "key-1", map[string]any{"status": "Posted over a flaky network"}); code != http.StatusNotFound {
		t.Fatalf("repeat after delete = %d, want 404", code)
	}
}

func TestStatusIdempotencyKeyScheduled(t *testing.T) {
	f := newFixture(t)
	at := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	code, first := f.postStatus(t, "alice", "sched", map[string]any{"status": "Later", "scheduled_at": at})
	if code != http.StatusOK || first["scheduled_at"] == nil {
		t.Fatalf("schedule = %d %v", code, first)
	}
	code, second := f.postStatus(t, "alice", "sched", map[string]any{"status": "Later", "scheduled_at": at})
	if code != http.StatusOK || second["id"] != first["id"] {
		t.Fatalf("repeat = %d %v, want %v", code, second["id"], first["id"])
	}
	scheduled, err := f.store.ListScheduledStatuses(context.Background(), f.ids["alice"], 40)
	if err != nil || len(scheduled) != 1 {
		t.Fatalf("scheduled = %d, %v; want 1", len(scheduled), err)
	}
}

func TestStatusIdempotencyKeyFailureAndInProgress(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	// A request rejected before posting does not use up its key.
	if code, _ := f.postStatus(t, "alice", "retry-me", map[string]any{"status": "x", "scheduled_at": "not a time"}); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad scheduled_at = %d", code)
	}
	if code, _ := f.postStatus(t, "alice", "retry-me", map[string]any{"status": "Fixed and posted"}); code != http.StatusOK {
		t.Fatalf("retry after a rejection = %d", code)
	}
	if n := f.countStatuses(t, "alice"); n != 1 {
		t.Fatalf("%d statuses, want 1", n)
	}

	// A repeat while the first request is still running waits, then gives up
	// without posting.
	t.Cleanup(api.SetStatusIdempotencyWait(200*time.Millisecond, 10*time.Millisecond))
	sum := sha256.Sum256([]byte("slow"))
	pending := &models.ComposeSubmission{AccountID: f.ids["alice"], Token: "api:" + hex.EncodeToString(sum[:]), Fingerprint: "api", CreatedAt: time.Now().UTC()}
	if claimed, _, err := f.store.ClaimComposeSubmission(ctx, pending, time.Now().UTC().Add(-time.Hour)); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if code, _ := f.postStatus(t, "alice", "slow", map[string]any{"status": "Racing"}); code != http.StatusConflict {
		t.Fatalf("repeat during the first request = %d, want 409", code)
	}
	if n := f.countStatuses(t, "alice"); n != 1 {
		t.Fatalf("a repeat posted while the first request ran (%d statuses)", n)
	}
}
