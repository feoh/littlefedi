package migrations

import (
	"context"

	"github.com/uptrace/bun"
)

// Fork migration: one row per web composer submission, keyed by the random
// token the composer form carries, so pressing Post again after a network
// error returns the first attempt's result instead of posting twice.
// location is empty while the first attempt is still running and holds its
// redirect target once it has succeeded. Housekeeping deletes rows after a
// day. The client API stores Idempotency-Key headers here too, with tokens
// prefixed "api:" (internal/api/status_idempotency.go).
func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `CREATE TABLE compose_submissions (
			account_id TEXT NOT NULL,
			token TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			location TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			PRIMARY KEY (account_id, token)
		)`)
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, `CREATE INDEX idx_compose_submissions_created_at ON compose_submissions (created_at)`)
		return err
	}, func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS compose_submissions`)
		return err
	})
}
