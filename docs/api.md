# REST API

Base path: `/api/v1`. Most endpoints accept a personal token, an OIDC ID token,
or a session token issued by the Android SSO device flow:

```sh
curl -H "Authorization: Bearer $TOKEN" https://shelf.example.com/api/v1/me
```

Personal tokens are created in **Settings → API tokens** and shown once. Scopes
are `read`, `write`, and `trmnl`. A `write` token also grants read access; a
`trmnl` token is intentionally limited to the feed.

The Android app signs in through the server's SSO using the public device
pairing endpoints (`POST /api/v1/auth/device/start` and
`POST /api/v1/auth/device/token`, with flat spec aliases at
`POST /auth/device/start` and `POST /auth/device/poll`). Starting returns a
6-character uppercase user code (alphabet `ABCDEFGHJKLMNPQRSTUVWXYZ23456789`,
no dash on the wire, e.g. `K7M4QX`) plus verification URLs. The user opens
`/auth/device` on a signed-in browser, enters the code (or follows
`verification_uri_complete`), and approves or cancels; legacy 8-character
`XXXX-XXXX` codes remain accepted during the overlap window. The resulting
bearer token is a session token with the `SESSION_TTL` lifetime (90 days by
default, sliding while active), the `read`, `write` and `trmnl` scopes, and
appears under **Settings → Where you're signed in** on the web where it can be
revoked. Polling an approved request consumes it atomically, so the device code
works exactly once; pending, denied, expired and unknown codes return distinct
400 error codes.

The live OpenAPI 3.1 document is at `/api/openapi.json`; a browsable reference
is at `/api/docs`.

## Errors

All failures use one envelope:

```json
{
  "error": {
    "code": "invalid_request",
    "message": "The play could not be saved.",
    "fields": { "played_at": "Use YYYY-MM-DD." }
  }
}
```

Validation failures are `422`, malformed JSON or pagination are `400`,
unauthenticated is `401` with `WWW-Authenticate: Bearer`, missing/invisible
resources are `404`, conflicts such as an already-running sync are `409`, and
rate limiting is `429` with `Retry-After: 60`.

## Pagination

List endpoints take `limit` (1–100, default 24) and `offset` (≥0):

```json
{
  "data": [],
  "pagination": { "limit": 24, "offset": 0, "total": 132, "has_more": true }
}
```

## Endpoints

| Method | Path | Scope | Notes |
| --- | --- | --- | --- |
| POST | `/auth/device/start` | public | Start device pairing login; returns `device_code`, 6-character `user_code` and verification URLs (rate limited per IP) |
| POST | `/auth/device/token` | public | Poll an approved device pairing login for a bearer session token; consumes the request once |
| GET | `/auth/config` | public | Demo availability and whether SSO is enabled |
| GET | `/me` | read | Current user and token scopes |
| GET | `/me/export` | read | JSON copy of profile, settings, shelf, plays and token metadata |
| DELETE | `/me` | token or session+CSRF | Delete the account and all owned data; last admin gets `409` |
| DELETE | `/players?name=&mode=` | write | Remove (`remove`) or replace (`anonymise`) a player name; scoped to own plays unless admin |
| GET | `/players` | read | Canonical players with play aggregates; `q` filters names/aliases, `limit` defaults to 50 and clamps to 1–200 |
| GET | `/players/suggest` | read | Lightweight autocomplete from the caller's own history; `q`, `limit` clamped to 10 |
| GET | `/players/{id}` | read | Player profile and statistics; another user's player id is `404`, never `403` |
| POST | `/players/merge` | write | Merge `source_id` into `target_id`; `400` invalid/self, `404` cross-user, `409` when both are on the same play |
| GET | `/games` | read | Filters: `q`, `barcode`, `players`, `max_playtime`, `min_weight`, `max_weight`, `category`, `mechanic`, `status`, `sort` |
| GET | `/games/{id}` | read | Full game, shelf state, setup notes, recent plays |
| PATCH | `/games/{id}` | write | Partial shelf update; send `null` to clear rating/price; `clear_barcode` clears the barcode |
| GET | `/pipeline` | read | Acquisition buckets: wishlist, want to play, preordered, for trade, owned-unplayed; `limit` 1–96 per bucket |
| GET | `/plays` | read | Filters: `game_id`, `year`, pagination |
| POST | `/plays` | write | Local play with optional players |
| GET | `/plays/{id}` | read | Play and players |
| PATCH | `/plays/{id}` | write | Local plays only |
| DELETE | `/plays/{id}` | write | Local plays only |
| GET | `/loans` | read | `status=open\|closed\|all` (default `open`), `limit` 1–100 (default 24) for closed history |
| POST | `/loans` | write | Lend an owned game; `201`, or `409` when it is already out |
| GET | `/loans/{id}` | read | One loan; another user's loan id is `404`, never `403` |
| POST | `/loans/{id}/return` | write | Close an open loan; body and `returned_at` are optional |
| GET | `/stats` | read | Lifetime and yearly aggregates |
| GET | `/sync` | read | Latest and recent sync runs |
| POST | `/sync` | write | Starts a sync; `202` or `409` |
| GET | `/trmnl` | trmnl | 800×480 display payload |
| POST | `/mcp` | `MCP_TOKEN` | MCP server (Streamable HTTP, JSON-RPC 2.0); read-only unless `MCP_WRITES=enabled`; not a `/v1` route and not authenticated with personal API tokens |

### Start a sync

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" \
  https://shelf.example.com/api/v1/sync
```

The response is `202` with the new run. Poll `GET /sync` or the web settings
page for progress. Triggering while a run is active returns `409`.

### Log a play

```sh
curl -X POST https://shelf.example.com/api/v1/plays \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "game_id": 17,
    "played_at": "2026-10-20",
    "location": "The kitchen table",
    "duration_minutes": 55,
    "players": [
      {"name": "Alex", "score": "42", "is_winner": true, "is_first_play": true},
      {"name": "Sam", "score": "38"}
    ],
    "notes": "Close one.",
    "client_play_id": "optional-idempotency-key"
  }'
```

`client_play_id` is optional and at most 128 characters. Send the same value
again to retry safely: the API answers `201` with the play created by the first
request rather than creating a second one.

Player names remain the recorded fact: the API never rewrites the spelling
stored on a play, including BoardGameGeek imports. When a name resolves to a
canonical player (by exact alias match ignoring case), each player entry in the
response also carries `player_id`; unlinked players omit it:

```json
{
  "data": {
    "players": [
      { "name": "Alex", "score": "42", "is_winner": true, "is_first_play": true, "player_id": 7 },
      { "name": "Sam", "score": "38", "is_winner": false, "is_first_play": false }
    ]
  }
}
```

BGG-imported plays (`origin: "bgg"`) cannot be edited or deleted through the
API; log a local correction instead.

### Loans

A loan records that an owned game is out with someone. At most one open loan
exists per game; dates are calendar days (`YYYY-MM-DD`), and `overdue`,
`days_out`, and `days_overdue` are derived by the server on every read.

Every loan has this shape (the embedded `game` is a reference, not the full
game resource):

```json
{
  "id": 1,
  "game": { "id": 9, "bgg_id": 1234, "name": "Patchwork", "thumbnail_url": "https://shelf.example.com/media/bgg/1234.jpg" },
  "borrower": "Sam",
  "contact": "",
  "lent_at": "2026-08-01",
  "due_at": "",
  "returned_at": "",
  "notes": "",
  "closed_reason": "",
  "overdue": false,
  "days_out": 101,
  "days_overdue": 0,
  "notified_at": ""
}
```

#### List loans

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://shelf.example.com/api/v1/loans?status=all&limit=10"
```

```json
{ "loans": [] }
```

`open` (the default) lists open loans oldest lend date first; `closed` lists
recently returned loans newest return date first; `all` returns open loans
followed by closed history. `limit` bounds only the closed section. Numeric
values outside 1–100 are clamped; a non-numeric value is `400`.

#### Lend a game

```sh
curl -X POST https://shelf.example.com/api/v1/loans \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"game_id": 17, "borrower": "Sam", "due_at": "2026-12-01", "notes": "Brought to game night"}'
```

`lent_at` defaults to today. The game must be on your owned shelf and must not
already have an open loan. The response is `201` with the loan in `data`.

#### Mark a loan returned

```sh
curl -X POST https://shelf.example.com/api/v1/loans/1/return \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"returned_at": "2026-11-09"}'
```

The body is optional; an empty or omitted `returned_at` means today. The closed
loan is returned in `data` with `closed_reason: "returned"` and stays in
`status=closed` history.

#### Get one loan

```sh
curl -H "Authorization: Bearer $TOKEN" \
  https://shelf.example.com/api/v1/loans/1
```

Loan failures use the standard envelope:

| Status | When |
| --- | --- |
| `404` | The loan does not exist, or belongs to another user |
| `409` | The game already has an open loan; the message names the game |
| `422` | The game is not owned, the borrower is missing, or a date is malformed |

### Shelf update

```sh
curl -X PATCH https://shelf.example.com/api/v1/games/17 \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"favorite": true, "user_rating": 8.5, "location": "Living room"}'
```

Ratings use half steps from 1 to 10. `"user_rating": null` clears a rating.
`setup_notes` stores the private per-game setup guide (up to 5000 characters).

`barcode` stores a local shelf barcode for the Android shelf scanner. It is
trimmed, must be 64 characters or fewer, and is unique per user across the
shelf; an empty or whitespace-only value clears it, as does
`"clear_barcode": true`. Sending `barcode` and `clear_barcode` together is
rejected with `422`. If another game on the same shelf already has that
barcode, the request fails with `409` and the error code `barcode_in_use`
without changing any data. Local shelf fields, including `location` and
`barcode`, survive BoardGameGeek re-syncs.

Every game resource (`/games`, `/games/{id}`, `/pipeline` bucket entries, the
`PATCH` response) includes `location` and `barcode` as strings, empty when
unset. `GET /games?barcode=...` matches the trimmed value exactly.

```sh
curl -X PATCH https://shelf.example.com/api/v1/games/17 \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"location": "Living room", "barcode": "9780141036144"}'
```

```json
{
  "error": {
    "code": "barcode_in_use",
    "message": "That barcode is already assigned to another game on your shelf."
  }
}
```

### Acquisition pipeline

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://shelf.example.com/api/v1/pipeline?limit=12"
```

The response always contains all five states in this fixed order:

```json
{
  "buckets": [
    { "state": "wishlist", "label": "Wishlist", "count": 14, "games": [] },
    { "state": "want_to_play", "label": "Want to play", "count": 3, "games": [] },
    { "state": "preordered", "label": "Preordered", "count": 1, "games": [] },
    { "state": "for_trade", "label": "For trade", "count": 2, "games": [] },
    { "state": "unplayed", "label": "Owned, never played", "count": 9, "games": [] }
  ]
}
```

`count` is the total number of matching games and `games` is capped at `limit`
(1–96, default 24) per bucket. Buckets are derived from the existing
BoardGameGeek collection flags, so a game can appear in more than one bucket;
the states are not mutually exclusive. Only the requesting user's games are
returned.

### Value fields on games

Every game resource (`/games`, `/games/{id}`, `/pipeline` bucket entries, the
`PATCH` response) includes:

| Field | Type | Meaning |
| --- | --- | --- |
| `acquisition_date` | string or null | `YYYY-MM-DD`, or `null` when unset |
| `price_paid_cents` | integer or null | Price paid in integer minor units (pence/cents), or `null` |
| `price_per_play_cents` | number or null | `price_paid_cents` divided by recorded play quantity, rounded to 2 decimals |
| `price_per_hour_cents` | number or null | `price_paid_cents` per hour of recorded table time, rounded to 2 decimals |

The derived metrics are `null` — never `0` — when undefined:

- `price_paid_cents` is integer minor units, not a decimal amount.
- `price_per_play_cents` divides by recorded play quantity (`plays.quantity`);
  the BGG `num_plays` counter is not added to the denominator.
- `price_per_hour_cents` only counts plays that recorded a duration, so it is
  `null` when no play for that game has one, even if plays exist. In that case
  `price_per_play_cents` is still present.
- A game with no recorded price has all cost fields `null` and is excluded from
  value totals rather than treated as free.

### Collection value in statistics

`GET /stats` adds a `collection_value` object alongside the existing `shelf`
block:

```json
{
  "data": {
    "collection_value": {
      "total_paid_cents": 124500,
      "paid_games": 27,
      "unplayed_capital_cents": 31200,
      "median_cost_per_play_cents": 480
    }
  }
}
```

`total_paid_cents` sums the recorded price of owned games; `paid_games` counts
owned games with a price; `unplayed_capital_cents` is the recorded spend on
owned games with no recorded plays; `median_cost_per_play_cents` is `null` when
no owned game has both a price and plays. All amounts are integer minor units.

### Players

Play entries link to canonical per-user players while keeping the recorded
`name` on every play unchanged. Statistics aggregate by canonical player, so
spelling variants count as one person once linked. List and suggest endpoints
are ordered by most recent play, then play frequency, then name.

#### List players

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://shelf.example.com/api/v1/players?q=al&limit=50"
```

`limit` defaults to 50; numeric values are clamped to 1–200. A non-numeric
limit is `400`. `q` is optional and matches names and aliases
case-insensitively. The response always contains a `players` array (empty when
there are no matches):

```json
{
  "players": [
    {
      "id": 7,
      "name": "Alex",
      "plays": 12,
      "wins": 5,
      "last_played_at": "2026-10-20",
      "aliases": ["Al", "Alex"]
    }
  ]
}
```

#### Suggest players

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://shelf.example.com/api/v1/players/suggest?q=al&limit=10"
```

Autocomplete returns the same player summary shape, limited to at most 10
players (the default; larger or non-positive values use 10). No history returns
`{"players":[]}` rather than an error.

#### Player profile

```sh
curl -H "Authorization: Bearer $TOKEN" \
  https://shelf.example.com/api/v1/players/7
```

The profile contains `total_plays`, `wins`, `win_rate` (0–1), `show_rates`
(false below three plays so rate-based sections can be omitted), `first_plays`,
`last_played_at`, `preferred_weight`, per-game records, head-to-head records
against other linked players, and the ten most recent plays. `recent_plays`
carry the recorded play spelling in `name`.

```json
{
  "player": {
    "id": 7,
    "name": "Alex",
    "aliases": ["Al", "Alex"],
    "total_plays": 12,
    "wins": 5,
    "win_rate": 0.4167,
    "show_rates": true,
    "first_plays": 3,
    "last_played_at": "2026-10-20",
    "preferred_weight": "Medium",
    "per_game": [
      { "game_id": 17, "game_name": "Catan", "plays": 6, "wins": 3, "win_rate": 0.5 }
    ],
    "head_to_head": [
      { "player_id": 9, "name": "Sam", "shared_plays": 4, "wins": 2, "opponent_wins": 2 }
    ],
    "recent_plays": [
      {
        "play_id": "pl_123",
        "game_id": 17,
        "game_name": "Catan",
        "name": "Alex",
        "played_at": "2026-10-20",
        "won": true
      }
    ]
  }
}
```

Another user's player id and unknown or malformed ids return `404`, never `403`.

#### Merge players

```sh
curl -X POST https://shelf.example.com/api/v1/players/merge \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"source_id": 8, "target_id": 7}'
```

```json
{ "merged": true, "source_id": 8, "target_id": 7 }
```

All play links move from `source_id` to `target_id`, the source aliases and
name are kept as aliases on the target, and the source player is removed in one
transaction. Recorded player names on plays are unchanged. Missing or
cross-user players return `404`; zero ids and self-merges return `400`; merging
two players already linked on the same play returns `409` without changing
either player.

### Venues

`GET /venues` lists the places your plays happen at. A venue is created the
first time a play is logged with that location; spellings are matched
case-insensitively and with punctuation folded, so "The Crown" and "the crown"
share one venue. The spelling first seen is kept for display.

```json
{
  "data": {
    "venues": [
      {
        "id": 3,
        "name": "The Crown",
        "plays": 14,
        "distinct_games": 9,
        "last_played_at": "2026-10-04T19:30:00Z"
      }
    ]
  }
}
```

Ordered by play count, busiest first. Only the caller's venues are returned.
Requires the `read` scope.

## TRMNL

```sh
curl -H "Authorization: Bearer $TRMNL_TOKEN" \
  https://shelf.example.com/api/v1/trmnl
```

Response shape:

```json
{
  "generated_at": "2026-10-23T08:00:00Z",
  "date": "2026-10-23",
  "stats": { "owned": 12, "unplayed": 4, "plays_this_year": 9 },
  "pick": { "game_id": 17, "name": "A Feast for Odin", "reason": "…", "cover_url": "https://…/media/bgg/109.jpg" },
  "recent": [],
  "shelf_of_shame": { "count": 4, "longest_waiting": "Pandemic Legacy", "longest_wait_days": 120 }
}
```

The pick is deterministic per user and date, using only owned, non-expansion
games with a preference for unplayed and long-waiting titles.
