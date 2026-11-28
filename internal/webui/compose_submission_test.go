package webui_test

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/webui"
)

var composeTokenField = regexp.MustCompile(`name="compose_token" value="([0-9a-f]{32})"`)

// composeFixture signs alice in and returns her account and a composer form
// carrying the home page's CSRF and compose tokens.
func composeFixture(t *testing.T) (*browser, *models.Account, url.Values) {
	t.Helper()
	b := newBrowser(t)
	b.signIn("alice", password)
	_, home := b.get("/")
	csrf := csrfPattern.FindStringSubmatch(home)
	token := composeTokenField.FindStringSubmatch(home)
	if csrf == nil || token == nil {
		t.Fatal("home page composer lacks a CSRF or compose token")
	}
	alice, err := b.store.GetAccountByUsernameDomain(context.Background(), "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	return b, alice, url.Values{
		"csrf_token": {csrf[1]}, "compose_token": {token[1]},
		"status": {"Posted once, whatever the network does"}, "visibility": {"public"},
	}
}

func countPosts(t *testing.T, b *browser, alice *models.Account, text string) int {
	t.Helper()
	statuses, err := b.store.GetAccountStatuses(context.Background(), alice.ID, alice.ID, nil, nil, nil, 40, false, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range statuses {
		if strings.Contains(s.ContentHTML, text) {
			n++
		}
	}
	return n
}

func TestComposerRendersAFreshTokenEachTime(t *testing.T) {
	b := newBrowser(t)
	b.signIn("alice", password)
	_, first := b.get("/")
	_, second := b.get("/")
	a, c := composeTokenField.FindStringSubmatch(first), composeTokenField.FindStringSubmatch(second)
	if a == nil || c == nil || a[1] == c[1] {
		t.Fatalf("compose tokens %v and %v: want two different ones", a, c)
	}
}

// Drafts are autosaved per account and composer context (app.js initDraft);
// edit and redraft always start from the post itself.
func TestComposerDraftKeys(t *testing.T) {
	b, alice, form := composeFixture(t)
	b.post("/statuses", form)
	statuses, err := b.store.GetAccountStatuses(context.Background(), alice.ID, alice.ID, nil, nil, nil, 1, false, false, false, false)
	if err != nil || len(statuses) != 1 {
		t.Fatalf("statuses = %v, %v", statuses, err)
	}
	id := statuses[0].ID
	draftKey := regexp.MustCompile(`data-draft-key="([^"]*)"`)
	for path, want := range map[string]string{
		"/":                            alice.ID + ":new",
		"/@alice/" + id:                alice.ID + ":reply:" + id,
		"/statuses/" + id + "/edit":    "",
		"/statuses/" + id + "/redraft": "",
	} {
		resp, body := b.get(path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `x-data="composerState"`) {
			t.Errorf("GET %s = %d without a composer", path, resp.StatusCode)
			continue
		}
		got := ""
		if m := draftKey.FindStringSubmatch(body); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("GET %s: draft key %q, want %q", path, got, want)
		}
	}
}

func TestComposeRetryAfterSuccessPostsOnce(t *testing.T) {
	b, alice, form := composeFixture(t)
	req := func() *http.Response {
		r, _ := http.NewRequest(http.MethodPost, b.server.URL+"/statuses", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Referer", b.server.URL+"/notifications")
		resp, _ := b.do(r)
		return resp
	}
	first := req()
	if first.StatusCode != http.StatusFound || first.Header.Get("Location") != "/notifications" {
		t.Fatalf("first post = %d to %q", first.StatusCode, first.Header.Get("Location"))
	}
	second := req()
	if second.StatusCode != http.StatusSeeOther || second.Header.Get("Location") != "/notifications" {
		t.Fatalf("retry = %d to %q, want 303 to the first attempt's result", second.StatusCode, second.Header.Get("Location"))
	}
	if n := countPosts(t, b, alice, "Posted once"); n != 1 {
		t.Fatalf("%d posts after a retry, want 1", n)
	}

	// Without a token (an old page, or no JavaScript involved in rendering it)
	// the composer behaves as before.
	form.Del("compose_token")
	b.post("/statuses", form)
	if n := countPosts(t, b, alice, "Posted once"); n != 2 {
		t.Fatalf("%d posts after a tokenless post, want 2", n)
	}
}

func TestComposeRetryWaitsForAnAttemptInProgress(t *testing.T) {
	ctx := context.Background()
	b, alice, form := composeFixture(t)
	t.Cleanup(webui.SetComposeSubmissionTimings(300*time.Millisecond, 10*time.Millisecond))
	token := form.Get("compose_token")
	pending := &models.ComposeSubmission{AccountID: alice.ID, Token: token, Fingerprint: webui.ComposeFingerprint(form), CreatedAt: time.Now().UTC()}
	if claimed, _, err := b.store.ClaimComposeSubmission(ctx, pending, time.Now().UTC().Add(-time.Hour)); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}

	// The first attempt never finishes within the wait: say so, post nothing.
	resp, body := b.post("/statuses", form)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "still being sent") {
		t.Fatalf("retry during the first attempt = %d %q", resp.StatusCode, body)
	}

	// The first attempt finishes while the retry waits: the retry gets its result.
	t.Cleanup(webui.SetComposeSubmissionTimings(5*time.Second, 10*time.Millisecond))
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = b.store.CompleteComposeSubmission(ctx, alice.ID, token, "/@alice/first")
	}()
	resp, _ = b.post("/statuses", form)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/@alice/first" {
		t.Fatalf("retry = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if n := countPosts(t, b, alice, "Posted once"); n != 0 {
		t.Fatalf("a retry posted while the first attempt was running (%d posts)", n)
	}
}

func TestComposeRetryTakesOverAnAbandonedAttempt(t *testing.T) {
	ctx := context.Background()
	b, alice, form := composeFixture(t)
	abandoned := &models.ComposeSubmission{AccountID: alice.ID, Token: form.Get("compose_token"), Fingerprint: webui.ComposeFingerprint(form), CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if claimed, _, err := b.store.ClaimComposeSubmission(ctx, abandoned, time.Now().UTC().Add(-2*time.Hour)); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if resp, _ := b.post("/statuses", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("retry of an abandoned attempt = %d", resp.StatusCode)
	}
	if n := countPosts(t, b, alice, "Posted once"); n != 1 {
		t.Fatalf("%d posts, want 1", n)
	}
}

func TestComposeFailureLetsTheTokenBeUsedAgain(t *testing.T) {
	ctx := context.Background()
	b, alice, form := composeFixture(t)
	form.Set("expires_at", "2000-01-01T00:00")
	if resp, _ := b.post("/statuses", form); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("post expiring in the past = %d, want 422", resp.StatusCode)
	}
	// The failed attempt released its claim.
	probe := &models.ComposeSubmission{AccountID: alice.ID, Token: form.Get("compose_token"), Fingerprint: "probe", CreatedAt: time.Now().UTC()}
	if claimed, existing, err := b.store.ClaimComposeSubmission(ctx, probe, time.Now().UTC().Add(-time.Hour)); err != nil || !claimed {
		t.Fatalf("token still held after a failed post: %+v, %v", existing, err)
	}
}

func TestComposeTokenReusedForADifferentPostStillPosts(t *testing.T) {
	b, alice, form := composeFixture(t)
	b.post("/statuses", form)
	// A page restored from history after posting carries the used token.
	form.Set("status", "Posted once, and then something else")
	if resp, _ := b.post("/statuses", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("second post = %d", resp.StatusCode)
	}
	if n := countPosts(t, b, alice, "Posted once"); n != 2 {
		t.Fatalf("%d posts, want both", n)
	}
}
