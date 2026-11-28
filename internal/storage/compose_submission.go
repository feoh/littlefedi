package storage

// Fork: idempotent web composer submissions (migration 9003).

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

// ClaimComposeSubmission records that a composer submission is starting. It
// returns claimed=true when the caller now owns the token: no row existed, or
// the existing row was still pending, had the same fingerprint, and was
// created before staleBefore (its request died without finishing or
// releasing it). Otherwise it returns the existing row and claimed=false.
// Pass UTC times: SQLite compares them as text.
func (s *bunStorage) ClaimComposeSubmission(ctx context.Context, sub *models.ComposeSubmission, staleBefore time.Time) (bool, *models.ComposeSubmission, error) {
	sub.Location = ""
	res, err := s.db.NewInsert().Model(sub).On("CONFLICT (account_id, token) DO NOTHING").Exec(ctx)
	if err != nil {
		return false, nil, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return true, nil, nil
	}

	existing := new(models.ComposeSubmission)
	err = s.db.NewSelect().Model(existing).
		Where("account_id = ?", sub.AccountID).Where("token = ?", sub.Token).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		// Pruned or released between the insert and this read: try once more.
		res, err = s.db.NewInsert().Model(sub).On("CONFLICT (account_id, token) DO NOTHING").Exec(ctx)
		if err != nil {
			return false, nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return true, nil, nil
		}
		return false, nil, errors.New("storage: compose submission changed while claiming it")
	}
	if err != nil {
		return false, nil, err
	}
	if existing.Location == "" && existing.Fingerprint == sub.Fingerprint && existing.CreatedAt.Before(staleBefore) {
		res, err := s.db.NewUpdate().Model((*models.ComposeSubmission)(nil)).
			Set("created_at = ?", sub.CreatedAt).
			Where("account_id = ?", sub.AccountID).Where("token = ?", sub.Token).
			// Only one of two concurrent takeovers can still match this.
			Where("location = ''").Where("created_at < ?", staleBefore).
			Exec(ctx)
		if err != nil {
			return false, nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return true, nil, nil
		}
	}
	return false, existing, nil
}

// CompleteComposeSubmission stores where a successful submission redirected.
func (s *bunStorage) CompleteComposeSubmission(ctx context.Context, accountID, token, location string) error {
	_, err := s.db.NewUpdate().Model((*models.ComposeSubmission)(nil)).
		Set("location = ?", location).
		Where("account_id = ?", accountID).Where("token = ?", token).
		Exec(ctx)
	return err
}

// ReleaseComposeSubmission forgets a submission that failed before posting,
// so the same token can be submitted again. A completed one is kept.
func (s *bunStorage) ReleaseComposeSubmission(ctx context.Context, accountID, token string) error {
	_, err := s.db.NewDelete().Model((*models.ComposeSubmission)(nil)).
		Where("account_id = ?", accountID).Where("token = ?", token).
		Where("location = ''").
		Exec(ctx)
	return err
}
