package storage

import (
	"context"
	"testing"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

func TestComposeSubmissionLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newSearchTestStore(t)
	now := time.Now().UTC()
	sub := func(token, fingerprint string, at time.Time) *models.ComposeSubmission {
		return &models.ComposeSubmission{AccountID: "a", Token: token, Fingerprint: fingerprint, CreatedAt: at}
	}
	claim := func(c *models.ComposeSubmission, staleBefore time.Time) (bool, *models.ComposeSubmission) {
		t.Helper()
		claimed, existing, err := s.ClaimComposeSubmission(ctx, c, staleBefore)
		if err != nil {
			t.Fatal(err)
		}
		return claimed, existing
	}

	if ok, _ := claim(sub("t1", "f", now), now.Add(-time.Minute)); !ok {
		t.Fatal("first claim refused")
	}
	if ok, existing := claim(sub("t1", "f", now), now.Add(-time.Minute)); ok || existing == nil || existing.Location != "" {
		t.Fatalf("second claim of a running attempt = %v, %+v", ok, existing)
	}
	// Once stale, exactly one of two retries takes it over.
	later := now.Add(time.Hour)
	if ok, _ := claim(sub("t1", "f", later), later.Add(-time.Minute)); !ok {
		t.Fatal("stale claim not taken over")
	}
	if ok, _ := claim(sub("t1", "f", later), later.Add(-time.Minute)); ok {
		t.Fatal("a second retry took over a claim that had just been renewed")
	}
	// A different fingerprint never takes over, stale or not.
	if ok, _ := claim(sub("t1", "other", later.Add(time.Hour)), later.Add(time.Minute)); ok {
		t.Fatal("a different post took over the claim")
	}

	if err := s.CompleteComposeSubmission(ctx, "a", "t1", "/done"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseComposeSubmission(ctx, "a", "t1"); err != nil {
		t.Fatal(err)
	}
	if ok, existing := claim(sub("t1", "f", later), later.Add(time.Hour)); ok || existing.Location != "/done" {
		t.Fatalf("completed submission = %v, %+v; release must keep it", ok, existing)
	}

	// Housekeeping drops rows older than a day, and only those.
	if ok, _ := claim(sub("old", "f", now.Add(-25*time.Hour)), now); !ok {
		t.Fatal("claim refused")
	}
	pruned, err := s.PruneExpiredData(ctx, now, now.Add(-time.Hour), now.Add(-time.Hour), 100)
	if err != nil || pruned.ComposeSubmissions != 1 {
		t.Fatalf("pruned %d compose submissions (%v), want 1", pruned.ComposeSubmissions, err)
	}
	if ok, _ := claim(sub("t1", "f", now), now.Add(-time.Minute)); ok {
		t.Fatal("prune removed a recent submission")
	}
}
