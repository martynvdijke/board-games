# The Shelf

A quiet, warm home for the board games you own, the plays you remember, and the
ones still waiting for their first outing.

The Shelf syncs a public BoardGameGeek collection, keeps a local play log and
shelf notes, and exposes the whole thing through a small REST API and a
token-protected TRMNL display feed. It is built as a single Go binary with
server-rendered HTML, a little TypeScript, and SQLite. No cloud account, no SPA,
no client-side database.

## What it does

- **A shelf worth browsing.** Cover-forward grid, compact list, instant search
  (with `/` or Ctrl/⌘K), filters for players, time, weight, category, mechanic,
  and ownership state shown as removable chips, a quick-log action on every
  card, plus a deliberately opinionated "on the table" pick.
- **Shelf of shame, gently.** Unplayed games are counted, filterable, and
  surfaced with how long they have been waiting.
- **Plays that stay yours.** Log plays with players, scores, winners, duration,
  location, and notes. Mark who was playing a game for the first time, and log
  the same group again in one click. Plays imported from BGG are read-only;
  locally logged plays can be edited or deleted.
- **Players who stay people.** Recorded names are never rewritten, but each
  play links to a canonical player so aliases can be merged explicitly and
  profiles show plays, win rate, per-game records, head-to-head and preferred
  weight. Player inputs autocomplete from your own history.
- **Setup guides that turn into teach sheets.** Keep per-game setup notes and up
  to 40 numbered photos with captions, reorder them, and read them as ordered
  steps when you teach the game. Visible only to you.
- **How it actually plays.** Logged durations are compared with the box
  playtime, per game and across the shelf, so "you average 95 minutes, the box
  says 60–90" is on the game page rather than in your head. Plays BGG reports
  but you never logged are counted too.
- **Where you play.** Venues are folded out of the free-text location field, so
  "The Crown" and "the crown" are one place, and the stats page shows how many
  plays and games each venue has seen.
- **BoardGameGeek in, not out.** BGG's public XML API2 is read-only. The Shelf
  imports your public collection, metadata, ratings, and play history, but it
  never writes back. See [BoardGameGeek limits](#boardgamegeek-limits).
- **One collection, several doors.** Server-rendered web UI, documented REST
  API with personal tokens, and an 800×480 TRMNL feed.
- **Know what is signed in.** Settings lists every active session with its
  device, address and last activity, and each API token shows when it was last
  used — and any of them can be revoked from there.
- **Made to live on a shelf.** Single-user friendly, multi-user capable, OIDC
  sign-in, one SQLite file, a non-root container, OpenTelemetry, and optional
  Umami analytics.

## Quick start (native)

Requirements: Go 1.27+, Node 24+, and a BoardGameGeek username.

```sh
cp .env.example .env
# Set a real SESSION_SECRET and your OIDC provider details in .env.
# For a local look around, set DEV_FAKE_AUTH=true and skip OIDC entirely.
set -a; . ./.env; set +a

npm install
npm run build
go run ./cmd/seed            # optional: 12 demo games and some plays
go run ./cmd/server
```

Open <http://localhost:6270>. With `DEV_FAKE_AUTH=true`, visiting
`/auth/login` signs you in as `owner@example.com` without an identity provider.
Never enable fake auth in production.

### Try a sync without touching BoardGameGeek

```sh
go run ./cmd/fakebgg -addr :6291
BGG_BASE_URL=http://127.0.0.1:6291/xmlapi2 go run ./cmd/server
```

The seed command sets the seeded user's BGG username to `alexplays`, which the
fake server understands.

## Docker

```sh
cp .env.example .env
# Edit .env. At minimum set SESSION_SECRET, BASE_URL, OIDC_* and BGG_USER_AGENT.
docker compose up -d --build
```

The compose file binds to `127.0.0.1:6270` by default, ready for an existing
reverse proxy. Data lives in the `shelf-data` volume at
`/data/boardgames.db`. Set `BIND_ADDR=0.0.0.0` only if you really want the
container exposed directly.

See [docs/deployment.md](docs/deployment.md) for Caddy and nginx examples,
proxy trust, and OIDC callback configuration.

## Sign-in and users

The first user to sign in becomes an admin. If an existing database has users
but no admin (for example after an out-of-band row change), the oldest account
is promoted to admin at startup so the instance stays administrable. Additional
users are created on first successful OIDC login. There is deliberately no
invitation or user management UI in v1. Restrict access with either:

```env
ALLOWED_EMAILS=you@example.com,partner@example.com
# and/or
ALLOWED_DOMAINS=example.com
```

Sessions are database-backed, hashed at rest, HttpOnly, SameSite=Lax, and
Secure in production. CSRF tokens protect every state-changing browser request.

## Personal API tokens

Create a token in **Settings → API tokens**. Tokens start with `bg_`, are
shown once, stored only as SHA-256 hashes, and carry scopes:

| Scope | Grants |
| --- | --- |
| `read` | `GET` access to your shelf, games, plays, players, stats, and sync status |
| `write` | Read plus shelf edits, play create/update/delete, and starting syncs |
| `trmnl` | The dedicated TRMNL feed only |

Bearer tokens use `Authorization: Bearer bg_...`. OIDC access tokens are also
accepted when the provider exposes a verifiable JWT. Requests are rate-limited
per user (120/minute) with `Retry-After` on 429.

```sh
curl -H "Authorization: Bearer $TOKEN" https://shelf.example.com/api/v1/games?limit=5
```

Full reference: `/api/docs` in the running app, or the OpenAPI JSON at
`/api/openapi.json`. See also [docs/api.md](docs/api.md). Play creation accepts
an optional `client_play_id`; retrying the same request with that key returns
the original play instead of creating a duplicate.

## MCP Server

The Shelf exposes a personal [Model Context Protocol](https://modelcontextprotocol.io/)
server over Streamable HTTP at `POST /api/mcp`. It uses a dedicated static
bearer token from `MCP_TOKEN` (not a user API token), sent as
`Authorization: Bearer <token>`. Every tool reads (and, when writes are
enabled, writes) the data of one primary user: set `MCP_USER_ID` to a specific
user ID, or leave it empty to use the oldest non-demo admin (falling back to
the oldest non-demo account, then the oldest account). Cookies, sessions and
CSRF are never accepted for MCP; bearer authentication is required.

Read-only tools are always available. Mutating tools are opt-in: set
`MCP_WRITES` to `1`, `true`, `yes`, or `enabled` (case-insensitive) to expose
them in `tools/list` and allow `tools/call`. When unset or false, write tools
are omitted and calling them returns an unknown-tool error. Writes are always
scoped to the primary user; another user's records behave as not found and are
never modified.

Requests are JSON-RPC 2.0. Supported methods are `initialize`, `ping`,
`tools/list`, `tools/call`, and notifications. Responses carry the negotiated
`MCP-Protocol-Version` header (supported legacy revisions: `2024-11-05`,
`2025-03-26`, `2025-06-18`, `2025-11-25`; default `2025-11-25`) and
`Cache-Control: no-store`. Non-POST requests return `405` with `Allow: POST`,
missing or invalid tokens return `401` with `WWW-Authenticate: Bearer`, and
JSON-RPC batches are rejected.

Available tools:

| Tool | Description |
| --- | --- |
| `list_games` | Shelf games with search, status, player, playtime, weight, category, mechanic and sort filters |
| `get_game` | Full game details, categories, mechanics, credits, shelf notes, location and recent plays |
| `list_plays` | Recorded plays, newest first, with optional game and year filters |
| `get_play_stats` | Yearly play totals, monthly counts, top games, leaderboard, weight bands and shelf value |
| `list_loans` | Open, closed, or all game loans with borrower, dates and overdue state |
| `collection_stats` | Owned/unplayed/wishlist counts, longest-waiting game and collection value |
| `pipeline` | Wishlist, want-to-play, preordered, for-trade and owned-never-played buckets |
| `list_venues` | Play venues with play counts, distinct games, last played date and decided plays |

All list tools accept an optional `limit` (default 100, max 500).

With `MCP_WRITES=enabled`, these additional tools are available for the same
primary user. They reuse the REST service validation, ownership scoping,
timestamps and side effects:

| Tool | Description |
| --- | --- |
| `update_collection` | Update shelf flags, rating (`1`-`10` half-steps or `clear_rating`), notes, setup notes, acquisition date, price (`clear_price`), location and condition on an existing shelf row |
| `create_play` | Record a local play (date not in the future, duration `0`-`1440`, quantity `1`-`50`, up to 20 players, optional `client_play_id` idempotency) |
| `update_play` | Update a local play; imported BGG plays are immutable |
| `delete_play` | Delete a local play; imported BGG plays are immutable |
| `lend_game` | Record an open loan for an owned game |
| `return_loan` | Mark an open loan returned |
| `remove_player` | Remove or anonymise a player name from the primary user's plays only |
| `start_sync` | Start a background BGG sync as the `api` trigger |
| `create_year_share` | Mint a public year-in-review share link when the year has a recap |
| `revoke_year_share` | Revoke one of the primary user's year-in-review share links |
| `set_privacy` | Set the primary user's analytics opt-out preference |
| `register_push_device` | Register or refresh an Android push device token for the primary user (token is never returned) |
| `unregister_push_device` | Remove a push device token owned by the primary user |

Excluded by design: account deletion, user/session/token management, BGG admin
tokens, push/FCM server secrets, admin routes, test-notification sends, and any
global settings.

Example OpenCode remote MCP configuration:

```json
{
  "mcp": {
    "servers": {
      "board-games": {
        "type": "remote",
        "url": "https://shelf.example.com/api/mcp",
        "headers": {
          "Authorization": "Bearer {file:/root/.config/opencode/secrets/board_games_mcp_token}"
        },
        "oauth": false,
        "disabled": false,
        "codemode": false
      }
    }
  }
}
```

Store the `MCP_TOKEN` value in the referenced secret file and keep it readable
only by its owner (`chmod 600`). For a quick check:

```sh
curl -X POST https://shelf.example.com/api/mcp \
  -H "Authorization: Bearer $MCP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

## TRMNL

The feed is designed for an 800×480 e-ink panel:

```sh
curl -H "Authorization: Bearer $TRMNL_TOKEN" \
  https://shelf.example.com/api/v1/trmnl
```

It returns today's stats, a deterministic daily pick with a human reason, five
recent plays, and the shelf of shame. The token needs the `trmnl` scope. A
pixel-exact preview is at `/trmnl/preview`, and all image URLs are absolute and
proxy-aware.

## Android companion

A Flutter companion app lives in [`mobile/`](mobile/). It signs in through the
server's SSO using a device pairing flow: the app shows a 6-character code,
the user approves it (or enters it manually) at `/auth/device` in a signed-in
browser, and the app keeps a 90-day sliding session, with a personal API token
as a fallback (create one under **Settings → API tokens**). It offers the shelf, game details, play
logging, statistics, shelf edits, sync progress, removable filter chips, a
"Pick for tonight" shuffle, "Log again" for repeat sessions, one-tap favourites,
BoardGameGeek links, and the same warm visual language. It also includes a
camera shelf scanner for looking up games by box barcode, QR label, or cover
title, linking unknown barcodes, shelving games by location, and printing QR
label sheets.

Download `the-shelf-<version>-android.apk` from a GitHub release, or build it:

```sh
cd mobile
flutter pub get
flutter build apk --release
adb install build/app/outputs/flutter-apk/app-release.apk
```

Release builds need Java 17. The app supports Android 7.0 (API 24) and newer.
Without a `mobile/android/key.properties` the APK
is debug-signed, which is fine for sideloading but not for store distribution.
The app supports optional OpenTelemetry (OTLP/HTTP) and Umami export via
compile-time dart-defines. See [docs/mobile.md](docs/mobile.md) for signing,
connection, telemetry, and the privacy-safe analytics event list.

## BoardGameGeek limits

BoardGameGeek's XML API2 has **no official write API**. The Shelf therefore:

- reads `/collection`, `/thing`, and `/plays` from BGG;
- imports ratings and play history;
- stores all local ratings, notes, statuses, and new plays only in its own
  SQLite database;
- does **not** update your BGG collection, log plays on BGG, or write ratings;
- cannot read private BGG collections.

BGG now requires an **application token** for every XML API2 request. Create an
application at [boardgamegeek.com/applications](https://boardgamegeek.com/applications)
and copy its token; approval can take a week or more. The token is
application-scoped, not per user: one token covers every BGG request this
instance makes for every shelf. Set `BGG_API_TOKEN` (or
`BGG_API_TOKEN_FILE`) at startup, or save it at runtime under
the **BoardGameGeek API** panel in Settings. That panel is admin-only and its
saved token takes precedence over the environment variable. A token saved
there is encrypted at rest with a key derived from `SESSION_SECRET`, never
rendered back into a page, and never returned by the API.

The app identifies itself with `BGG_USER_AGENT`, which must include a contact
address in parentheses, and rate-limits requests to roughly one per second.
Use a descriptive value such as `TheShelf/1.0 (you@example.com)`.

Sync happens on demand and on a per-user schedule (default every six hours, or
six hours after the last successful run). Collection and thing metadata are
refreshed at most every 30 days; play history is idempotent by BGG play ID.

## Configuration

All configuration is environment-based. The complete annotated list lives in
[`.env.example`](.env.example). The important ones:

| Variable | Default | Purpose |
| --- | --- | --- |
| `APP_NAME` | `The Shelf` | Product name in the UI |
| `ENV` | `development` | `production` enables secure cookies, JSON logs, HSTS |
| `PORT` | `6270` | HTTP listen port |
| `BASE_URL` | `http://localhost:6270` | Public URL used for OIDC and absolute image links |
| `DATABASE_PATH` | `./data/boardgames.db` | SQLite file; parent directory is created |
| `SESSION_SECRET` | dev-only generated | Required in production, 32+ random bytes |
| `SESSION_TTL` | `2160h` | Session lifetime (90 days) for browser and Android SSO sessions; active sessions slide forward |
| `OIDC_ISSUER` | — | Issuer URL; discovery is automatic |
| `OIDC_CLIENT_ID` / `OIDC_CLIENT_SECRET` | — | OIDC client credentials (`OIDC_CLIENT_SECRET_FILE` reads a mounted secret) |
| `OIDC_REDIRECT_URL` | `BASE_URL/auth/callback` | Override only if it differs |
| `ALLOWED_EMAILS` / `ALLOWED_DOMAINS` | empty | Optional allowlist |
| `BGG_USER_AGENT` | dev placeholder | Must contain a contact in parentheses in production |
| `BGG_API_TOKEN` | empty | Application-scoped BGG API token; `_FILE` reads a mounted secret |
| `BGG_SYNC_INTERVAL` | `6h` | Default schedule for new users |
| `REMINDERS_ENABLED` | `false` | Opt in to loan reminders; needs a notifier configured |
| `LOAN_REMINDER_DAYS` | `14` | Minimum wait between reminders for the same loan |
| `LOAN_IDLE_REMINDER_DAYS` | `30` | First nudge for a loan with no due date |
| `SHOP_CURRENCY` | `GBP` | Display currency (ISO 4217) for collection value; label only, never a conversion |
| `DEMO_USER_ENABLED` | `false` | Public demo account; defaults on only for the Play review host |
| `DEMO_USER_EMAIL` | `demo@theshelf.local` | Demo account email shown to visitors |
| `DEMO_USER_NAME` | `Shelf Demo` | Demo display name |
| `DEMO_USER_TOKEN` | empty | Published read+write token for the mobile demo; required when enabled in production |
| `MCP_TOKEN` | empty | Bearer token for the MCP server at `POST /api/mcp`; empty disables it |
| `MCP_USER_ID` | empty | User whose data the MCP server reads/writes; empty uses the oldest non-demo admin/account |
| `MCP_WRITES` | empty | Opt-in to mutating MCP tools; `1`, `true`, `yes` or `enabled` enables writes, anything else stays read-only |
| `TRUSTED_PROXIES` | loopback | CIDRs allowed to set forwarded headers |
| `METRICS_ENABLED` | `true` | Expose Prometheus metrics at `/metrics` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | Optional OTLP trace/metric export |
| `UMAMI_URL` / `UMAMI_WEBSITE_ID` | empty | Optional privacy-friendly analytics |
| `LEGAL_CONTROLLER_NAME` | app-specific fallback | Controller named on `/privacy`, `/terms`, `/account/delete` |
| `LEGAL_CONTACT_EMAIL` | empty | Privacy and deletion contact |
| `LEGAL_CONTACT_ADDRESS` | empty | Optional postal address |
| `LEGAL_HOSTING_REGION` | `the European Union` | Hosting region shown in the policy |
| `VERSION` | `dev` | Build/release version shown in logs |
| `DEV_FAKE_AUTH` | `false` | Local/e2e only; never in production |

Secrets are redacted from the startup config log.

### Play Store demo account

The Play review host publishes a shared, non-admin demo so reviewers can try
the app without an OIDC account. Leave it off on private instances.

1. Set `DEMO_USER_ENABLED=true` (it is on by default only for
   `board-games.vandijke.xyz`).
2. Generate a random secret in the shell:
   `printf 'bg_%s\n' "$(openssl rand -hex 32)"`. Put that value in
   `DEMO_USER_TOKEN`. The server hashes it at boot and installs it on the demo
   account, so it is never stored in plaintext. Rotate by generating a new value
   and restarting. In production the token must start with `bg_`.
3. Optionally change `DEMO_USER_EMAIL` and `DEMO_USER_NAME`. Restart the server;
   the demo user and sample data are created if missing.

The web login page then shows **Try the demo**, and
`GET /api/v1/auth/config` exposes the demo email and token to the mobile app.
Anyone can sign in and write to the demo, so treat it as public and keep no real
personal data in it. The operator may reset it on restart, and it is recreated
with sample data if it is deleted. Rotate the token like any other credential.
Disabling the demo revokes the demo token and any active demo sessions.

## Development

```sh
task install          # Go, npm, Playwright, frontend build
task seed             # demo data
task run              # server on :6270
task fakebgg          # fake BGG API on :6291
task test             # Go tests
task test:web         # Vitest
task test:e2e         # Playwright with a fresh seeded DB
task check            # gofmt, vet, Go tests, typecheck, Vitest, e2e, production build
```

The frontend is deliberately small: Vite + TypeScript + Tailwind 4, built into
`internal/web/static` and embedded in the binary. There is no React/Vue runtime.
For asset watching, run `npm run dev` alongside a Go server that has been built
at least once.

### Project shape

```text
cmd/server          HTTP entrypoint and graceful shutdown
cmd/seed            representative local data
cmd/fakebgg         offline BGG XML API for tests and demos
internal/auth       OIDC, sessions, CSRF, personal tokens
internal/bgg        XML API2 client, data models, fake server
internal/collection catalogue, shelf queries, sync orchestration
internal/plays      play repository, validation, statistics
internal/trmnl      feed builder, deterministic pick, image proxy/cache
internal/api        REST API, OpenAPI, docs
internal/web        templates, handlers, embedded Vite assets
internal/db         SQLite open/pragmas and migrations
internal/observability  logs, traces, metrics, request middleware
web/                TypeScript and Tailwind source
e2e/                Playwright and axe tests
openspec/           the change specification and task history
```

Data model in one breath: a shared `games` catalogue (plus category, mechanic,
designer, and publisher junctions and an FTS5 index) joined to per-user
`user_games` shelf state; `plays` and `play_players` record history; `sync_runs`
records progress; `users`, `sessions`, `api_tokens`, and `user_settings` hold
identity and preferences.

## Observability and analytics

OpenTelemetry is wired through the HTTP server, BGG client, sync orchestration,
SQLite transactions, and play creation. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to
export traces and metrics; Prometheus metrics are also available at `/metrics`.
Incoming W3C `traceparent` headers are honoured, `X-Trace-ID` is returned to the
caller, and HTTP logs carry request, trace, and span IDs. The OpenTelemetry
service name is configurable with `OTEL_SERVICE_NAME` and defaults to
`boardgames`.

Umami is entirely optional. Set both `UMAMI_URL` and `UMAMI_WEBSITE_ID` and the
script is loaded with a CSP that allows both its script and its `/api/send`
beacon. The app emits a deliberately small, allowlisted set of events:

| Event | Properties |
| --- | --- |
| `theme_changed` | `theme` |
| `shelf_search` | `has_query` (boolean only) |
| `play_submitted` | `mode` (`create`/`edit`) |
| `sync_started` | none |

Game names, search text, notes, and player names are never sent. Unknown events
or properties are dropped in the client helper before they reach Umami.
Signed-in users can object to analytics under **Settings → Privacy controls**,
which stores a per-user opt-out; while it is set the Umami script is not loaded
for that user. This is the GDPR Article 21 objection route.

## CI, releases, and dependency updates

- **CI** (`.github/workflows/ci.yaml`) runs on every pull request and non-main
  push: frontend build, TypeScript typecheck, Vitest, `gofmt`, `go vet`, Go
  tests with coverage, and the full Playwright + axe suite.
- **Release** (`.github/workflows/release.yaml`) runs CI on `main`, then uses
  Semantic Release to tag versions, update `CHANGELOG.md`, `package.json`, and
  `package-lock.json`, and publish `martynvandijke/board-games` and
  `ghcr.io/martynvdijke/board-games` with both `latest` and the release version.
  The version is baked into the image through the `VERSION` build argument and
  exposed to the app as an environment variable.
- **Renovate** (`.github/workflows/renovate.yml` + `renovate.json`) checks Go,
  npm, Docker, and GitHub Actions updates three times a day and automerges
  non-0.x updates.
- **Workflow lint** runs actionlint, zizmor, and pinned-action checks; stale
  branches are archived and cleaned up weekly.

Repository secrets are managed from the homelab central secrets file. On the
host that owns that file:

```sh
~/homelab/scripts/add-repo-secrets.sh ~/projects/board-games --dry-run
~/homelab/scripts/add-repo-secrets.sh ~/projects/board-games
```

The script sets the global OTLP, Docker Hub, Gotify, Renovate, and TRMNL
secrets for this repository. `GITHUB_TOKEN` is provided automatically by
Actions. No application credentials are stored in the repository.

## Operations

- `GET /healthz` is liveness, `GET /readyz` checks the database.
- `/metrics` exposes Prometheus metrics when enabled.
- SIGINT/SIGTERM drains HTTP, stops the scheduler, and closes SQLite cleanly.
- SQLite uses WAL, foreign keys, a five-second busy timeout, and normal sync.
- Backups and restore: [docs/backup.md](docs/backup.md).

## Licence

Private project. BoardGameGeek data remains subject to BGG's terms. Game covers
are proxied and cached locally to avoid hot-linking.
