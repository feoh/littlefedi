package models

import (
	"time"

	"github.com/uptrace/bun"
)

// ComposeSubmission records one web composer submission (fork migration
// 9003). Fingerprint summarises what was submitted, so a token reused for a
// different post is not mistaken for a retry. Location is empty while the
// first attempt runs and holds its redirect target once it succeeded.
type ComposeSubmission struct {
	bun.BaseModel `bun:"table:compose_submissions"`
	AccountID     string    `bun:"account_id,pk,notnull"`
	Token         string    `bun:"token,pk,notnull"`
	Fingerprint   string    `bun:"fingerprint,notnull"`
	Location      string    `bun:"location,notnull"`
	CreatedAt     time.Time `bun:"created_at,notnull"`
}
