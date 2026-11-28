package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
)

func newSearchTestStore(t *testing.T) *bunStorage {
	t.Helper()
	return newSearchTestStoreWithTimeout(t, 10000)
}

func newSearchTestStoreWithTimeout(t *testing.T, busyTimeoutMillis int) *bunStorage {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "littlefedi.db") + fmt.Sprintf(
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)", busyTimeoutMillis)
	store, err := NewBunStorage(dsn, 4, 4, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.RunMigrations(context.Background()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	return store.(*bunStorage)
}

func searchTestAccount(t *testing.T, s *bunStorage, username string) *models.Account {
	t.Helper()
	base := "https://test.example/users/" + username
	account := &models.Account{
		Username: username, ActorURI: base, InboxURI: base + "/inbox", OutboxURI: base + "/outbox",
		FollowersURI: base + "/followers", FollowingURI: base + "/following",
		PublicKeyPem: "pem", PublicKeyID: base + "#main-key", DisplayName: username,
		CreatedAt: time.Now(), UpdatedAt: time.Now(), Approved: true,
	}
	if err := s.CreateAccount(context.Background(), account); err != nil {
		t.Fatalf("CreateAccount(%s): %v", username, err)
	}
	return account
}

var searchTestSeq int

func searchTestStatus(t *testing.T, s *bunStorage, author *models.Account, html string, edit func(*models.Status)) *models.Status {
	t.Helper()
	searchTestSeq++
	status := &models.Status{
		AccountID: author.ID, ContentHTML: html, Visibility: models.VisibilityPublic,
		URI:       fmt.Sprintf("%s/statuses/%d", author.ActorURI, searchTestSeq),
		CreatedAt: time.Now().Add(time.Duration(searchTestSeq) * time.Second),
	}
	if edit != nil {
		edit(status)
	}
	if err := s.CreateStatus(context.Background(), status); err != nil {
		t.Fatalf("CreateStatus: %v", err)
	}
	return status
}

func searchIDs(t *testing.T, s *bunStorage, query, viewerID string) []string {
	t.Helper()
	found, err := s.SearchStatuses(context.Background(), query, nil, viewerID, 0, 40)
	if err != nil {
		t.Fatalf("SearchStatuses(%q): %v", query, err)
	}
	ids := make([]string, 0, len(found))
	for _, st := range found {
		ids = append(ids, st.ID)
	}
	return ids
}

func TestStatusSearchText(t *testing.T) {
	got := StatusSearchText(
		`<p>Hello <a href="https://example.com/x" class="mention">@<span>bob</span></a></p><p>Fish &amp; chips</p>`,
		"  food\tCW ", "")
	if want := "Hello @bob Fish & chips food CW"; got != want {
		t.Fatalf("StatusSearchText = %q, want %q", got, want)
	}
	if got := StatusSearchText("", "", ""); got != "" {
		t.Fatalf("StatusSearchText of nothing = %q", got)
	}
}

func TestStatusSearchMatchQuery(t *testing.T) {
	for query, want := range map[string]string{
		"linux":          `"linux"`,
		"  open \n src ": `"open src"`,
		`say "hi"`:       `"say ""hi"""`,
	} {
		if got, ok := statusSearchMatchQuery(query); !ok || got != want {
			t.Errorf("statusSearchMatchQuery(%q) = %q, %v; want %q", query, got, ok, want)
		}
	}
	for _, query := range []string{"", "ab", " é  "} {
		if _, ok := statusSearchMatchQuery(query); ok {
			t.Errorf("statusSearchMatchQuery(%q) should defer to the LIKE scan", query)
		}
	}
}

func TestSearchStatusesUsesIndex(t *testing.T) {
	ctx := context.Background()
	s := newSearchTestStore(t)
	if !s.statusSearchReady(ctx) {
		t.Fatal("a new database should start with the index ready")
	}
	alice := searchTestAccount(t, s, "alice")
	bob := searchTestAccount(t, s, "bob")

	linked := searchTestStatus(t, s, alice, `<p>Running <a href="https://example.com/linux" class="x">FreeBSD</a> today</p>`, nil)
	warned := searchTestStatus(t, s, alice, `<p>body</p>`, func(st *models.Status) { st.Summary = "Spoilers ahead" })
	private := searchTestStatus(t, s, bob, `<p>secret freebsd plans</p>`, func(st *models.Status) { st.Visibility = models.VisibilityPrivate })
	boost := searchTestStatus(t, s, bob, `<p>Running FreeBSD today</p>`, func(st *models.Status) { st.BoostOfID = &linked.ID })
	contextOnly := searchTestStatus(t, s, bob, `<p>FreeBSD thread reply</p>`, func(st *models.Status) { st.ContextOnly = true })
	_, _ = boost, contextOnly

	cases := []struct {
		query, viewer string
		want          []string
	}{
		{"freebsd", "", []string{linked.ID}},                 // case-insensitive; boost, context-only and private left out
		{"FREEBSD", bob.ID, []string{private.ID, linked.ID}}, // the author finds their own private post, newest first
		{"running freebsd", "", []string{linked.ID}},         // a phrase across a tag boundary
		{"linux", "", nil},                                   // only in an href
		{"class", "", nil},                                   // only in markup
		{"ilers ahe", "", []string{warned.ID}},               // a substring of the content warning
		{"zzqqxx", "", nil},
	}
	for _, dense := range []bool{false, true} {
		if dense {
			old := statusSearchDenseMatches
			statusSearchDenseMatches = 1
			t.Cleanup(func() { statusSearchDenseMatches = old })
		}
		for _, c := range cases {
			if got := searchIDs(t, s, c.query, c.viewer); !slices.Equal(got, c.want) {
				t.Errorf("dense=%v search %q as %q = %v, want %v", dense, c.query, c.viewer, got, c.want)
			}
		}
	}

	// A counter update rewrites the whole row but must not reindex it.
	var before, after int64
	idOf := func() int64 {
		var id int64
		if err := s.db.NewSelect().Table("status_search_ids").Column("id").Where("status_id = ?", linked.ID).Scan(ctx, &id); err != nil {
			t.Fatalf("status_search_ids: %v", err)
		}
		return id
	}
	before = idOf()
	linked.FavouritesCount = 3
	if err := s.UpdateStatus(ctx, linked); err != nil {
		t.Fatal(err)
	}
	if after = idOf(); after != before {
		t.Errorf("an update that kept the text reindexed the status (%d -> %d)", before, after)
	}

	// Editing the text replaces what the index holds.
	linked.ContentHTML = "<p>Running OpenBSD today</p>"
	if err := s.UpdateStatusContent(ctx, linked); err != nil {
		t.Fatal(err)
	}
	if got := searchIDs(t, s, "freebsd", ""); len(got) != 0 {
		t.Errorf("old text still matches after an edit: %v", got)
	}
	if got := searchIDs(t, s, "openbsd", ""); !slices.Equal(got, []string{linked.ID}) {
		t.Errorf("new text does not match after an edit: %v", got)
	}

	// Deleting a status removes it from the index.
	if err := s.DeleteStatus(ctx, linked.ID); err != nil {
		t.Fatal(err)
	}
	if got := searchIDs(t, s, "openbsd", ""); len(got) != 0 {
		t.Errorf("deleted status still found: %v", got)
	}
	var left int
	if err := s.db.NewRaw("SELECT count(*) FROM status_search WHERE status_search MATCH ?", `"openbsd"`).Scan(ctx, &left); err != nil || left != 0 {
		t.Errorf("index entries left for a deleted status: %d, %v", left, err)
	}

	// Queries too short for the trigram index still work through the scan.
	if got := searchIDs(t, s, "bo", ""); !slices.Equal(got, []string{warned.ID}) {
		t.Errorf("short query = %v, want %v", got, []string{warned.ID})
	}
}

// queryPlan returns SQLite's plan for a statement, one step per line.
func queryPlan(t *testing.T, s *bunStorage, query string, args ...any) string {
	t.Helper()
	rows, err := s.sqldb.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v\n%s", err, query)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	return plan.String()
}

// Searching or backfilling through the context_only index reads every
// status, which is what made search take minutes. No plan may use it, and
// none may scan the statuses table outright except the dense strategy, which
// walks it newest first and stops after a page.
func TestStatusSearchQueryPlans(t *testing.T) {
	s := newSearchTestStore(t)
	account := "someone"
	plans := map[string]string{
		"backfill": queryPlan(t, s, statusSearchBackfillSQL, "a", "b"),
	}
	for _, dense := range []bool{false, true} {
		for _, viewer := range []string{"", "viewer"} {
			for _, accountID := range []*string{nil, &account} {
				var dest []*models.Status
				q := s.statusSearchQuery(&dest, `"linux"`, dense, accountID, viewer).Limit(20).String()
				plans[fmt.Sprintf("dense=%v viewer=%q account=%v", dense, viewer, accountID != nil)] = queryPlan(t, s, q)
			}
		}
	}
	for name, plan := range plans {
		t.Logf("%s:\n%s", name, plan)
		if strings.Contains(plan, "idx_statuses_context_only") {
			t.Errorf("%s uses the context_only index:\n%s", name, plan)
		}
		if !strings.HasPrefix(name, "dense=true") && regexp.MustCompile(`(?m)^SCAN (status|statuses)\b`).MatchString(plan) {
			t.Errorf("%s scans statuses:\n%s", name, plan)
		}
	}
}

func TestBackfillStatusSearch(t *testing.T) {
	ctx := context.Background()
	s := newSearchTestStore(t)
	alice := searchTestAccount(t, s, "alice")
	var want []string
	for i := range 5 {
		st := searchTestStatus(t, s, alice, fmt.Sprintf("<p>backfill <b>number</b> %d</p>", i), nil)
		want = append([]string{st.ID}, want...)
	}
	searchTestStatus(t, s, alice, "<p>backfill number boost</p>", func(st *models.Status) { st.BoostOfID = &want[0] })

	// Return to the state a database is in right after the migration: statuses
	// that predate the index, which is not ready yet.
	for _, stmt := range []string{
		"DELETE FROM status_search_ids",
		"UPDATE status_search_state SET done = FALSE, cursor = ''",
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if s.statusSearchReady(ctx) {
		t.Fatal("index should not be ready before the backfill")
	}
	// Until then search keeps the LIKE scan over the HTML.
	if got := searchIDs(t, s, "backfill <b>number", ""); !slices.Equal(got, want) {
		t.Errorf("scan before backfill = %v, want %v", got, want)
	}

	oldBatch, oldPause := statusSearchBackfillBatch, statusSearchBackfillPause
	statusSearchBackfillBatch, statusSearchBackfillPause = 2, 0
	t.Cleanup(func() { statusSearchBackfillBatch, statusSearchBackfillPause = oldBatch, oldPause })

	// A cancelled run stops without marking the index ready.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.BackfillStatusSearch(cancelled); err == nil {
		t.Fatal("cancelled backfill reported success")
	}
	if err := s.BackfillStatusSearch(ctx); err != nil {
		t.Fatalf("BackfillStatusSearch: %v", err)
	}
	if !s.statusSearchReady(ctx) {
		t.Fatal("index not ready after the backfill")
	}
	if got := searchIDs(t, s, "backfill number", ""); !slices.Equal(got, want) {
		t.Errorf("indexed search = %v, want %v", got, want)
	}
	var indexed int
	if err := s.db.NewRaw("SELECT count(*) FROM status_search_ids").Scan(ctx, &indexed); err != nil || indexed != len(want) {
		t.Errorf("indexed %d statuses (%v), want %d without the boost", indexed, err, len(want))
	}
	// Running it again once ready does nothing.
	if err := s.BackfillStatusSearch(ctx); err != nil {
		t.Fatal(err)
	}
}

// On production the first backfill stopped for good on SQLITE_BUSY while the
// instance was writing. It has to wait for the database instead.
func TestBackfillStatusSearchWaitsOutABusyDatabase(t *testing.T) {
	ctx := context.Background()
	s := newSearchTestStoreWithTimeout(t, 20)
	alice := searchTestAccount(t, s, "alice")
	for i := range 4 {
		searchTestStatus(t, s, alice, fmt.Sprintf("<p>busy %d</p>", i), nil)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM status_search_ids; UPDATE status_search_state SET done = FALSE, cursor = ''"); err != nil {
		t.Fatal(err)
	}

	old := []time.Duration{statusSearchBackfillPause, statusSearchBackfillBusyWait, statusSearchBackfillMaxWait}
	oldBatch := statusSearchBackfillBatch
	statusSearchBackfillBatch = 1
	statusSearchBackfillPause, statusSearchBackfillBusyWait, statusSearchBackfillMaxWait = 0, 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		statusSearchBackfillBatch = oldBatch
		statusSearchBackfillPause, statusSearchBackfillBusyWait, statusSearchBackfillMaxWait = old[0], old[1], old[2]
	})

	// Another connection holds the write lock well past the busy timeout.
	holder, err := s.sqldb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.BackfillStatusSearch(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("backfill returned while the database was locked: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := holder.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("BackfillStatusSearch: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("backfill did not finish after the lock was released")
	}
	if !s.statusSearchReady(ctx) {
		t.Fatal("index not ready after the backfill")
	}
	if got := searchIDs(t, s, "busy", ""); len(got) != 4 {
		t.Errorf("found %d statuses after the backfill, want 4", len(got))
	}
}
