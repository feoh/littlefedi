## Crazy pants important note for folks running "Stock" LittleFedi!

There have already been questions from folks wanting to run my fork "over" an
already existing LittleFedi instance.

Don't do it. My fork adds several database migrations, and I've done zero work
testing that path, because I don't *have* a pre-existing LittleFedi to test 
with!

## About This Fork

This is an unofficial personal fork of [littleFedi](https://littlefedi.org),
the small ActivityPub server by Stefano Marinelli and the Little Computer
People. Upstream does not publish a public git repository; it releases source
tarballs at <https://littlefedi.org/downloads/>.

If you have ANY questions or concerns about this fork, please contact me at 
feoh@feoh.org or on social media. DO NOT contact the Little Computer People!

## Branches

- `upstream` holds unmodified upstream source releases, one commit per release,
  each tagged `upstream/<version>` and recording the tarball's SHA-256.
- `main` is `upstream` plus the changes in this fork.

To pick up a new release, verify the tarball against its `.sha256` file, then
replace the tree on `upstream` with its contents, commit and tag it, and merge
`upstream` into `main`.

## Changes from upstream

- The composer sends the post with Ctrl+Enter (Cmd+Enter on macOS) from any of
  its fields, and the Post button's tooltip says so.
- Attachments you pick, paste or drop show as thumbnails right under the
  composer's text, each with its own alt text field and a remove button, as
  in Mastodon. Upstream only listed their file names in the media panel. The
  CSP now allows `blob:` images and media, which these thumbnails, the
  preview tab's attachments and the poster frame drawn from a picked video
  all need; upstream's CSP blocked all three.
- A profile's "Add to list" menu can also create a new list: type a name
  under the existing lists and "Create list and add" makes the list and adds
  the account to it, returning to the profile. Upstream only linked to the
  lists page, and only when you had no lists. It uses the lists page's
  defaults (replies to list members, not exclusive).
- Pressing Post again after a network error never posts twice. Each
  rendered composer carries a one-time token; a repeat of a submission that
  went through redirects to its result, and one that arrives while the first
  is still being processed waits for it (up to 15 seconds, then says the
  post is still being sent). This covers attachments, polls, scheduled posts
  and redrafts. A failed attempt frees its token for another try, and a
  page restored from history that submits different text posts normally.
  Tokens are kept for a day (fork migration 9003). A post that gets no
  response at all is sent once more after a second, with the same token,
  while the Post button is disabled and a notice says it is retrying; if
  that fails too, the usual network error shows and the text stays.
- The composer saves what you are writing (text, visual editor content,
  content warning and visibility) in the browser as you type, and brings it
  back after a reload, a failed post or leaving the page. A new post, each
  reply and each quote keep separate drafts, per account. A draft is
  cleared when its post succeeds and dropped after three days. Edit and
  redraft always open with the post itself.
- A profile's notify bell shows whether it is on. On, it is a filled accent
  button with a solid bell, and the profile's details carry a "Post
  notifications on" badge; off, it is a grey outline. Upstream drew both
  the same apart from the bell's colour, which some themes made identical.
  Toggling the bell returns to the profile with a message confirming the
  change.
- Streamed posts wait while you are writing in a composer (focus is in it, or
  your last click or tap was), so the editor no longer jumps away when one
  arrives. They are added once you click, tap or tab elsewhere.
- A unit test suite (upstream omits its own from the public release). Every
  package has happy-path tests; shared fixtures live in `internal/testutil`.
- Push notifications work with Mastodon's mobile apps, Ivory and Tuba. The
  push API follows Mastodon's behaviour: it accepts form-encoded requests,
  returns `server_key` and `standard`, sends the legacy `aesgcm` encoding
  unless a client asks for RFC 8291, and sends Mastodon's payload fields,
  including the app's access token (sealed at rest when
  `LITTLEFEDI_FEDERATION_KEY_ENCRYPTION_KEY` is set) and the numeric
  notification ID. It also accepts the `follower` policy, keeps alerts a
  client turned off, and lets a new login on the same device take over its
  push endpoint.
- Three Catppuccin themes (Frappé, Macchiato, Mocha), each pairing its dark
  flavor with Latte for light mode, from the official palette v1.8.0.
- The client API, its push and its streaming use Mastodon's notification
  types only; littleFedi's own (follow_accept, emoji reactions, follow
  imports and so on) reach API clients only when they ask with `types[]`,
  and stay visible in the web UI. littleFedi also sends Mastodon's `poll`
  (a poll you created or voted in ended) and `admin.sign_up` notifications.
- Notification lists (both the v1 and grouped v2 APIs) include Mastodon's
  pagination links for fetching older notifications and refreshing for newer
  ones, preserving notification-type filters across pages.
- `POST /api/v1/statuses` honours Mastodon's `Idempotency-Key` header: a
  repeat of a key gets the status (or scheduled status) the first request
  made, with 200, instead of a second post; a 404 if that post has since
  been deleted. As in Mastodon the key alone decides, per account. A repeat
  that arrives while the first request is still running waits up to 15
  seconds for it, then gets a 409. Keys are kept for a day (Mastodon keeps
  them an hour), in the table the web composer's tokens use.
- The client API adds `GET /api/v1/accounts?id[]=`, `/api/v1/accounts/lookup`
  and `/api/v1/accounts/familiar_followers`, which Mastodon for iOS uses.
- The OAuth consent page also answers at `/oauth/authorize/`, with a
  trailing slash, which is the URL toot opens. Mastodon accepts both.
- Status search (web UI and client API) uses a full-text index on SQLite, so
  it takes milliseconds rather than reading every stored status; a search
  with few matches on a million statuses took minutes. It still matches any
  substring, ignoring case, but only of the text a reader sees: markup and
  link targets no longer match, while a phrase that spans formatting now
  does. Queries under three characters, PostgreSQL, and an existing database
  until a background job has indexed its statuses (logged at startup) keep
  the old scan. For 1.2 million statuses the index takes about 550 MB. The
  app registers an SQL function the index needs, so the `sqlite3` shell can
  read and delete statuses but not insert or edit them.
- The instance documents carry every media limit Mastodon's apps require
  (without them Mastodon for iOS cannot load notifications), and
  `image_matrix_limit` is a pixel count, as in Mastodon.

Fork database migrations are numbered from 9001 up. bun names a migration by
its number alone, so sharing a number with a later upstream migration would
skip that migration.

## Tests

    go test ./...                # everything, including a build-and-run smoke test
    go test -short ./...         # skips the binary smoke test and the go list check
    go test -tags blog ./...     # the build the release binaries use

The database-backed tests use a throwaway SQLite file per test, so they need no
setup. Tests that would reach the network instead point the code's HTTP client
at a local server, keeping its policy checks in place.

One test is skipped on purpose: `TestRegisterRequiresApproval` in
`internal/accounts` documents an upstream bug. `models.Account.Approved` is
tagged `default:true`, and bun writes DEFAULT for a zero-valued field, so an
account registered while `auth.require_approval` is on is stored approved.

## Lint

[prek](https://github.com/j178/prek) runs gofmt, `go vet`, eslint and
golangci-lint before each commit and `go test -short` before each push:

    prek install                 # once per clone
    prek run --all-files

golangci-lint reports only lines changed since the `upstream` branch, since
upstream's own code has findings this fork leaves alone. None of the hooks
reformat files, so upstream files stay as released.

## Releases

Release binaries are built like upstream's, with the official Go toolchain
(not a distribution's patched one) and `-tags blog`; with those, the upstream
source reproduces upstream's published binary byte for byte. Fork builds add
`+feoh.N` to the version.

## License

The original MIT license and notices in `LICENSE`, `NOTICE.md` and
`THIRD_PARTY_LICENSES.md` apply. Changes made in this fork are released under
the same MIT License.
