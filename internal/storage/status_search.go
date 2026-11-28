package storage

// Fork: full-text status search on SQLite. The index, its triggers and the
// reasons for its shape are described in migration 9002.

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/content"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

// statusSearchFunction is the SQL function the index triggers call. Every
// connection the storage package opens registers it; a connection without it
// (the sqlite3 shell, say) can read and delete statuses but not insert them or
// change their text.
const statusSearchFunction = "littlefedi_search_text"

// statusSearchMinRunes is the shortest query the trigram index can answer.
// Shorter queries keep the old LIKE scan.
const statusSearchMinRunes = 3

// statusSearchDenseMatches is where search switches strategy. Below it,
// search fetches every matching status and sorts them by date. At or above
// it, matches are common enough that walking statuses newest first and
// checking each against the index finds a page sooner. Variables so tests
// can reach both strategies and several backfill batches with little data.
var (
	statusSearchDenseMatches  = 20000
	statusSearchBackfillBatch = 1000
	// The pause between batches is as long as a batch's write on production
	// (about 0.25 s), so the instance's own transactions see the backfill
	// commit at most a few times a second.
	statusSearchBackfillPause = 250 * time.Millisecond
	// After the database was busy the backfill waits statusSearchBackfillBusyWait
	// per consecutive failure, up to statusSearchBackfillMaxWait.
	statusSearchBackfillBusyWait = time.Second
	statusSearchBackfillMaxWait  = 30 * time.Second
)

var searchWhitespace = regexp.MustCompile(`\s+`)

// StatusSearchText is the text the search index holds for a status: what a
// reader sees of its content, its content warning and, for local statuses,
// the source it was written in.
func StatusSearchText(contentHTML, summary, contentSource string) string {
	parts := make([]string, 0, 3)
	for _, part := range []string{content.PlainText(contentHTML), summary, contentSource} {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return searchWhitespace.ReplaceAllString(strings.Join(parts, " "), " ")
}

// statusSearchMatchQuery turns a search into an FTS5 phrase. With the trigram
// tokenizer a phrase matches wherever the text contains it, ignoring case.
// Runs of whitespace collapse to one space, as they do in the indexed text.
func statusSearchMatchQuery(query string) (string, bool) {
	query = strings.TrimSpace(searchWhitespace.ReplaceAllString(query, " "))
	if utf8.RuneCountInString(query) < statusSearchMinRunes {
		return "", false
	}
	return `"` + strings.ReplaceAll(query, `"`, `""`) + `"`, true
}

// statusSearchReady reports whether every status has been indexed, so search
// can rely on the index alone.
func (s *bunStorage) statusSearchReady(ctx context.Context) bool {
	if s.dialect != "sqlite" {
		return false
	}
	var done bool
	err := s.db.NewSelect().Table("status_search_state").Column("done").Where("id = 1").Scan(ctx, &done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("storage: status search state unreadable, using the slow scan", "error", err)
	}
	return err == nil && done
}

// searchStatusesIndexed answers SearchStatuses from the full-text index. It
// returns ok=false when the index cannot answer this query, and the caller
// falls back to the LIKE scan.
func (s *bunStorage) searchStatusesIndexed(ctx context.Context, query string, accountID *string, viewerID string, offset, limit int) (statuses []*models.Status, ok bool, err error) {
	match, ok := statusSearchMatchQuery(query)
	if !ok || !s.statusSearchReady(ctx) {
		return nil, false, nil
	}

	var matches int
	if err := s.db.NewRaw(
		`SELECT count(*) FROM (SELECT 1 FROM status_search WHERE status_search MATCH ? LIMIT ?)`,
		match, statusSearchDenseMatches,
	).Scan(ctx, &matches); err != nil {
		return nil, true, err
	}
	if matches == 0 {
		return []*models.Status{}, true, nil
	}
	err = s.statusSearchQuery(&statuses, match, matches >= statusSearchDenseMatches, accountID, viewerID).
		Limit(limit).
		Offset(offset).
		Scan(ctx)
	return statuses, true, err
}

// statusSearchQuery selects the statuses matching an FTS5 phrase, newest
// first. dense picks the strategy for common terms (see
// statusSearchDenseMatches).
func (s *bunStorage) statusSearchQuery(dest *[]*models.Status, match string, dense bool, accountID *string, viewerID string) *bun.SelectQuery {
	// The unary + keeps SQLite from driving the query through the index on
	// context_only, which nearly every status shares; that plan is what made
	// the old search read the whole table.
	q := s.db.NewSelect().Model(dest).
		Where("+status.context_only = FALSE").
		Where("+status.boost_of_id IS NULL")
	if viewerID != "" {
		q = q.Where(
			"(+status.visibility IN ('public', 'unlisted', 'local', 'local_unlisted') OR status.account_id = ?)",
			viewerID,
		)
	} else {
		q = q.Where("+status.visibility IN ('public', 'unlisted', 'local', 'local_unlisted')")
	}
	if accountID != nil && *accountID != "" {
		q = q.Where("status.account_id = ?", *accountID)
	}

	if dense {
		q = q.Where(`EXISTS (
			SELECT 1 FROM status_search_ids AS ids
			JOIN status_search ON status_search.rowid = ids.id
			WHERE ids.status_id = status.id AND status_search MATCH ?)`, match)
	} else {
		q = q.Where(`status.id IN (
			SELECT ids.status_id FROM status_search_ids AS ids
			WHERE ids.id IN (SELECT rowid FROM status_search WHERE status_search MATCH ?))`, match)
	}
	return q.Order("status.created_at DESC")
}

// statusSearchBackfillSQL indexes the eligible statuses in an id range. The
// unary + matters here too: through the context_only index, each batch read
// the whole table (32 s per batch on production).
const statusSearchBackfillSQL = `INSERT OR IGNORE INTO status_search_ids (status_id)
	SELECT id FROM statuses
	WHERE id > ? AND id <= ? AND +context_only = FALSE AND +boost_of_id IS NULL
	ORDER BY id`

// BackfillStatusSearch indexes the statuses that existed before the search
// index did, a batch at a time, then marks the index ready. It resumes where
// it stopped, so a restart costs nothing, and returns at once once the index
// is complete. New and changed statuses are indexed by triggers meanwhile.
func (s *bunStorage) BackfillStatusSearch(ctx context.Context) error {
	if s.dialect != "sqlite" || s.statusSearchReady(ctx) {
		return nil
	}
	var cursor string
	if err := s.db.NewSelect().Table("status_search_state").Column("cursor").Where("id = 1").Scan(ctx, &cursor); err != nil {
		return err
	}
	started := time.Now()
	slog.Info("storage: indexing statuses for search", "resume_after", cursor)
	indexed, busy := 0, 0
	for {
		last, n, err := s.backfillStatusSearchBatch(ctx, cursor)
		pause := statusSearchBackfillPause
		switch {
		case err != nil && isSQLiteBusy(err) && ctx.Err() == nil:
			// The instance's own writes come first: wait and try the batch
			// again rather than give up.
			busy++
			pause = min(time.Duration(busy)*statusSearchBackfillBusyWait, statusSearchBackfillMaxWait)
			if busy%10 == 1 {
				slog.Warn("storage: status search indexing waiting for the database", "attempts", busy, "error", err)
			}
		case err != nil:
			return err
		case n == 0:
			slog.Info("storage: status search index ready", "statuses", indexed, "duration", time.Since(started).Round(time.Second))
			return nil
		default:
			busy = 0
			cursor = last
			indexed += n
			if indexed%(100*statusSearchBackfillBatch) == 0 {
				slog.Info("storage: indexing statuses for search", "done", indexed)
			}
		}
		// Leave room between batches for the writes the instance is serving.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// backfillStatusSearchBatch indexes the next batch of statuses after cursor
// and returns the last id it covered and how many statuses it looked at, or
// marks the index ready when none are left. Each write is its own statement:
// a transaction that read first could not take the write lock once another
// writer had committed (SQLITE_BUSY, which the busy timeout does not wait
// out), and the insert is idempotent, so a batch whose cursor update fails is
// simply redone.
func (s *bunStorage) backfillStatusSearchBatch(ctx context.Context, cursor string) (string, int, error) {
	var ids []string
	if err := s.db.NewSelect().Table("statuses").Column("id").
		Where("id > ?", cursor).Order("id").Limit(statusSearchBackfillBatch).
		Scan(ctx, &ids); err != nil {
		return "", 0, err
	}
	if len(ids) == 0 {
		_, err := s.db.ExecContext(ctx, `UPDATE status_search_state SET done = TRUE WHERE id = 1`)
		return "", 0, err
	}
	last := ids[len(ids)-1]
	if _, err := s.db.ExecContext(ctx, statusSearchBackfillSQL, cursor, last); err != nil {
		return "", 0, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE status_search_state SET cursor = ? WHERE id = 1`, last); err != nil {
		return "", 0, err
	}
	return last, len(ids), nil
}
