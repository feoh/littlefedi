package webui_test

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/accounts"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/federation"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/media"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/models"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/storage"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/testutil"
	"brew.bsd.cafe/littlecomputerpeople/littlefedi/internal/webui"
)

const password = "a-long-enough-test-password"

var csrfPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

type browser struct {
	t      *testing.T
	server *httptest.Server
	client *http.Client
	store  storage.Storage
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	ctx := context.Background()
	cfg := testutil.NewConfig(t, "")
	store := testutil.NewStore(t)
	signer, err := federation.SetupInstanceActor(ctx, store, testutil.Domain)
	if err != nil {
		t.Fatal(err)
	}
	federator := federation.NewFederator(store, testutil.Domain, signer, "littleFedi-test")
	if _, err := accounts.BootstrapLocalAccount(ctx, store, testutil.Domain, "alice", password, true); err != nil {
		t.Fatal(err)
	}
	handler := webui.NewHandler(store, federator, cfg, testutil.Domain, "", "", cfg.Media.Path,
		cfg.Media.MaxFileSize, true, true, nil, media.NewProxy(false, "", testutil.Domain))
	r := chi.NewRouter()
	handler.RegisterRoutes(r)
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &browser{t: t, server: server, client: client, store: store}
}

func (b *browser) do(req *http.Request) (*http.Response, string) {
	b.t.Helper()
	req.Header.Set("Origin", b.server.URL)
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (b *browser) get(path string) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.server.URL+path, nil)
	return b.do(req)
}

func (b *browser) post(path string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.server.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

func (b *browser) signIn(user, pass string) *http.Response {
	b.t.Helper()
	resp, _ := b.post("/auth/sign_in", url.Values{"username": {user}, "password": {pass}})
	return resp
}

func TestSignInPageRenders(t *testing.T) {
	b := newBrowser(t)
	resp, body := b.get("/auth/sign_in")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="password"`) {
		t.Errorf("sign-in page = %d", resp.StatusCode)
	}
	for _, path := range []string{"/static/app.js", "/static/app.css"} {
		if resp, _ := b.get(path); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d", path, resp.StatusCode)
		}
	}
}

func TestSignInRejectsWrongPassword(t *testing.T) {
	b := newBrowser(t)
	b.signIn("alice", "not the password")
	if _, body := b.get("/"); strings.Contains(body, `id="composer-text"`) {
		t.Error("a wrong password produced a signed-in session")
	}
}

func TestSignInComposeAndSeePost(t *testing.T) {
	ctx := context.Background()
	b := newBrowser(t)
	resp := b.signIn("alice", password)
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign in = %d", resp.StatusCode)
	}

	resp, home := b.get("/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("home = %d", resp.StatusCode)
	}
	if !strings.Contains(home, `id="composer-text"`) {
		t.Fatal("home page has no composer")
	}
	// The fork's keyboard shortcut: the composer listens for Ctrl/Cmd+Enter
	// and the Post button advertises it.
	if !strings.Contains(home, `@keydown="submitShortcut($event)"`) {
		t.Error("composer form does not wire the Ctrl+Enter handler")
	}
	// html/template writes "+" as &#43; inside attributes; browsers decode it.
	if decoded := html.UnescapeString(home); !strings.Contains(decoded, `aria-keyshortcuts="Control+Enter Meta+Enter"`) || !strings.Contains(decoded, `title="Ctrl+Enter (⌘+Enter on a Mac)"`) {
		t.Error("Post button does not advertise the shortcut")
	}

	match := csrfPattern.FindStringSubmatch(home)
	if match == nil {
		t.Fatal("no CSRF token on the home page")
	}
	resp, _ = b.post("/statuses", url.Values{"csrf_token": {match[1]}, "status": {"Posted from the web composer"}, "visibility": {"public"}})
	if resp.StatusCode >= 400 {
		t.Fatalf("compose = %d", resp.StatusCode)
	}

	alice, _ := b.store.GetAccountByUsernameDomain(ctx, "alice", nil)
	statuses, err := b.store.GetAccountStatuses(ctx, alice.ID, alice.ID, nil, nil, nil, 20, false, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range statuses {
		found = found || strings.Contains(s.ContentHTML, "Posted from the web composer")
	}
	if !found {
		t.Fatal("the composed post was not stored")
	}

	if _, profile := b.get("/@alice"); !strings.Contains(profile, "Posted from the web composer") {
		t.Error("the post does not appear on alice's profile")
	}
}

func TestComposeRequiresCSRFToken(t *testing.T) {
	b := newBrowser(t)
	b.signIn("alice", password)
	resp, _ := b.post("/statuses", url.Values{"csrf_token": {"forged"}, "status": {"forged post"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("compose with a forged token = %d, want 403", resp.StatusCode)
	}
}

func TestCrossSiteSignInRejected(t *testing.T) {
	b := newBrowser(t)
	req, _ := http.NewRequest(http.MethodPost, b.server.URL+"/auth/sign_in", strings.NewReader(url.Values{"username": {"alice"}, "password": {password}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	req, _ = http.NewRequest(http.MethodPost, b.server.URL+"/auth/sign_in", strings.NewReader(url.Values{"username": {"alice"}, "password": {password}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin sign-in = %d, want 403", resp.StatusCode)
	}
}

func TestCatppuccinThemesAreServed(t *testing.T) {
	b := newBrowser(t)
	for _, id := range []string{"catppuccin-frappe", "catppuccin-macchiato", "catppuccin-mocha"} {
		resp, css := b.get("/static/theme-" + id + ".css")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("theme-%s.css = %d", id, resp.StatusCode)
			continue
		}
		for _, want := range []string{`:root[data-theme="` + id + `"]`, `prefers-color-scheme:dark`, `data-appearance="black"`, `--on-accent`} {
			if !strings.Contains(css, want) {
				t.Errorf("theme-%s.css lacks %q", id, want)
			}
		}
	}
}

// listMenuFixture signs alice in, creates bob, and returns alice, bob and the
// CSRF token from bob's profile page. follow controls whether alice follows bob.
func listMenuFixture(t *testing.T, follow bool) (*browser, *models.Account, *models.Account, string, string) {
	t.Helper()
	ctx := context.Background()
	b := newBrowser(t)
	b.signIn("alice", password)
	alice, err := b.store.GetAccountByUsernameDomain(ctx, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	bob := testutil.CreateLocalAccount(t, b.store, "bob")
	if follow {
		if err := b.store.CreateFollow(ctx, &models.Follow{AccountID: alice.ID, TargetAccountID: bob.ID, URI: alice.ActorURI + "#follows/bob", State: models.FollowAccepted}); err != nil {
			t.Fatal(err)
		}
	}
	_, profile := b.get("/@bob")
	match := csrfPattern.FindStringSubmatch(profile)
	if match == nil {
		t.Fatal("no CSRF token on bob's profile")
	}
	return b, alice, bob, match[1], profile
}

func TestProfileListMenuOffersNewList(t *testing.T) {
	_, _, _, _, profile := listMenuFixture(t, true)
	for _, want := range []string{`class="profile-list-new"`, `action="/lists"`, `id="profile-new-list-title"`, "Create list and add"} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile list menu lacks %q", want)
		}
	}
}

func TestProfileCreateListAddsAccount(t *testing.T) {
	ctx := context.Background()
	b, alice, bob, csrf, _ := listMenuFixture(t, true)
	resp, _ := b.post("/lists", url.Values{"csrf_token": {csrf}, "title": {"Pals"}, "acct": {"bob"}, "from_profile": {"1"}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/@bob?list_added=1" {
		t.Fatalf("create from profile = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	lists, err := b.store.ListLists(ctx, alice.ID)
	if err != nil || len(lists) != 1 || lists[0].Title != "Pals" {
		t.Fatalf("lists = %v, %v", lists, err)
	}
	members, err := b.store.ListAccountsForList(ctx, lists[0].ID, nil, nil, 0)
	if err != nil || len(members) != 1 || members[0].ID != bob.ID {
		t.Fatalf("members = %v, %v", members, err)
	}
	if _, profile := b.get("/@bob?list_added=1"); !strings.Contains(profile, "Added to list") || !strings.Contains(profile, ">Pals</button>") {
		t.Error("profile does not confirm the add or list the new list")
	}
}

func TestProfileCreateListRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, title, wantLocation, wantMessage string
		follow                                 bool
	}{
		{"not followed", "Pals", "/@bob?list_error=follow", "Follow this account before adding it to a list.", false},
		{"blank title", "   ", "/@bob?list_error=title", "Give the new list a name.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, alice, _, csrf, _ := listMenuFixture(t, tc.follow)
			resp, _ := b.post("/lists", url.Values{"csrf_token": {csrf}, "title": {tc.title}, "acct": {"bob"}, "from_profile": {"1"}})
			if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != tc.wantLocation {
				t.Fatalf("create = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
			}
			if lists, _ := b.store.ListLists(ctx, alice.ID); len(lists) != 0 {
				t.Errorf("a refused create left %d lists", len(lists))
			}
			if _, profile := b.get(tc.wantLocation); !strings.Contains(html.UnescapeString(profile), tc.wantMessage) {
				t.Errorf("profile does not show %q", tc.wantMessage)
			}
		})
	}
	// Only known keys reach the page.
	b, _, _, _, _ := listMenuFixture(t, true)
	if _, profile := b.get("/@bob?list_error=" + url.QueryEscape("<b>x</b>")); strings.Contains(profile, `class="info-message" role="alert"`) {
		t.Error("an unknown list_error value produced a message")
	}
}

func TestProfileBellShowsState(t *testing.T) {
	ctx := context.Background()
	b, alice, bob, csrf, profile := listMenuFixture(t, true)
	if strings.Contains(profile, "bell-on") || strings.Contains(profile, "Post notifications on") {
		t.Fatal("a fresh follow renders the bell as on")
	}

	resp, _ := b.post("/accounts/"+bob.ID+"/notify", url.Values{"csrf_token": {csrf}, "notify": {"true"}, "from_profile": {"1"}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/@bob?notify=on" {
		t.Fatalf("bell on = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if f, err := b.store.GetFollowByPair(ctx, alice.ID, bob.ID); err != nil || !f.Notify {
		t.Fatalf("notify not stored: %v", err)
	}
	_, profile = b.get("/@bob?notify=on")
	profile = html.UnescapeString(profile)
	for _, want := range []string{"follow-btn follow bell-btn bell-on", "Post notifications on", "You'll get a notification whenever @bob posts."} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile with the bell on lacks %q", want)
		}
	}
	// Coming back later, without the confirmation, still shows the state.
	if _, later := b.get("/@bob"); !strings.Contains(later, "bell-on") || !strings.Contains(later, "Post notifications on") || strings.Contains(html.UnescapeString(later), "You'll get a notification") {
		t.Error("a later visit does not show the bell as on, or repeats the confirmation")
	}
	// A stale ?notify=off does not contradict the stored state.
	if _, stale := b.get("/@bob?notify=off"); strings.Contains(html.UnescapeString(stale), "You won't get notifications") {
		t.Error("a stale notify=off showed a confirmation while the bell is on")
	}

	resp, _ = b.post("/accounts/"+bob.ID+"/notify", url.Values{"csrf_token": {csrf}, "notify": {"false"}, "from_profile": {"1"}})
	if resp.Header.Get("Location") != "/@bob?notify=off" {
		t.Fatalf("bell off redirected to %q", resp.Header.Get("Location"))
	}
	_, profile = b.get("/@bob?notify=off")
	profile = html.UnescapeString(profile)
	if strings.Contains(profile, "bell-on") || strings.Contains(profile, "Post notifications on") || !strings.Contains(profile, "You won't get notifications when @bob posts any more.") {
		t.Error("profile with the bell off shows the wrong state or no confirmation")
	}
}
