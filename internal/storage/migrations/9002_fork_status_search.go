package migrations

import (
	"context"

	"github.com/uptrace/bun"
)

// Fork migration: a full-text index for status search on SQLite. Search used
// to match lower(content_html) LIKE '%q%', which reads every status on every
// search; on a database with a million federated statuses one search took
// minutes.
//
// status_search is a contentless FTS5 table with the trigram tokenizer, so a
// quoted query still matches any case-insensitive substring of three or more
// characters, as LIKE did. It holds the text a reader sees, produced by the
// littlefedi_search_text function that the storage package registers on every
// connection, so markup and link targets no longer match.
//
// FTS5 addresses rows by integer rowid. statuses has a TEXT primary key, so its
// own rowid can change on VACUUM; status_search_ids gives each status a stable
// INTEGER PRIMARY KEY instead. Inserting into it indexes the status and
// deleting from it removes the index entry, and triggers on statuses keep it in
// step with every insert, text change and delete.
//
// Statuses that existed before this migration are indexed by a background
// backfill (BackfillStatusSearch). status_search_state records its progress,
// and search keeps the old scan until done is set.
//
// PostgreSQL keeps the LIKE search, so this migration does nothing there.
func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		if db.Dialect().Name().String() != "sqlite" {
			return nil
		}
		for _, stmt := range []string{
			`CREATE TABLE status_search_ids (
				id INTEGER PRIMARY KEY,
				status_id TEXT NOT NULL UNIQUE
			)`,
			`CREATE VIRTUAL TABLE status_search USING fts5(
				body, content='', contentless_delete=1, tokenize='trigram'
			)`,
			`CREATE TABLE status_search_state (
				id INTEGER PRIMARY KEY CHECK (id = 1),
				cursor TEXT NOT NULL DEFAULT '',
				done BOOLEAN NOT NULL DEFAULT FALSE
			)`,
			`INSERT INTO status_search_state (id, cursor, done)
				VALUES (1, '', NOT EXISTS (SELECT 1 FROM statuses))`,
			`CREATE TRIGGER status_search_ids_ai AFTER INSERT ON status_search_ids BEGIN
				INSERT INTO status_search (rowid, body)
				SELECT new.id, littlefedi_search_text(content_html, summary, content_source)
				FROM statuses WHERE id = new.status_id;
			END`,
			`CREATE TRIGGER status_search_ids_ad AFTER DELETE ON status_search_ids BEGIN
				DELETE FROM status_search WHERE rowid = old.id;
			END`,
			// Search never returns boost wrappers or context-only statuses, so
			// they are not indexed. Deleting first makes a re-insert of the same
			// id reindex it.
			`CREATE TRIGGER statuses_search_ai AFTER INSERT ON statuses BEGIN
				DELETE FROM status_search_ids WHERE status_id = new.id;
				INSERT INTO status_search_ids (status_id)
				SELECT new.id WHERE new.context_only = FALSE AND new.boost_of_id IS NULL;
			END`,
			// Whole-row updates (counters, cached previews) rewrite every column,
			// so reindex only when the indexed text or eligibility changed.
			`CREATE TRIGGER statuses_search_au AFTER UPDATE ON statuses
			WHEN old.content_html IS NOT new.content_html
				OR old.summary IS NOT new.summary
				OR old.content_source IS NOT new.content_source
				OR old.context_only IS NOT new.context_only
				OR old.boost_of_id IS NOT new.boost_of_id
				OR old.id IS NOT new.id
			BEGIN
				DELETE FROM status_search_ids WHERE status_id = old.id;
				INSERT INTO status_search_ids (status_id)
				SELECT new.id WHERE new.context_only = FALSE AND new.boost_of_id IS NULL;
			END`,
			`CREATE TRIGGER statuses_search_ad AFTER DELETE ON statuses BEGIN
				DELETE FROM status_search_ids WHERE status_id = old.id;
			END`,
		} {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}, func(ctx context.Context, db *bun.DB) error {
		if db.Dialect().Name().String() != "sqlite" {
			return nil
		}
		for _, stmt := range []string{
			`DROP TRIGGER IF EXISTS statuses_search_ad`,
			`DROP TRIGGER IF EXISTS statuses_search_au`,
			`DROP TRIGGER IF EXISTS statuses_search_ai`,
			`DROP TRIGGER IF EXISTS status_search_ids_ad`,
			`DROP TRIGGER IF EXISTS status_search_ids_ai`,
			`DROP TABLE IF EXISTS status_search_state`,
			`DROP TABLE IF EXISTS status_search`,
			`DROP TABLE IF EXISTS status_search_ids`,
		} {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
}
