# Android companion

The Android app is a Flutter client for the same REST API as the web UI. It
lives in `mobile/` and ships as a sideloadable APK. It is intentionally a
companion, not an offline copy: the server remains the source of truth.

## Install

Download `the-shelf-<version>-android.apk` from a GitHub release, or build it
yourself:

```sh
cd mobile
flutter pub get
flutter build apk --release
adb install build/app/outputs/flutter-apk/app-release.apk
```

Release builds require Java 17. The app requires Android 7.0 (API 24) or newer.
On a machine where `java` points at an older JDK:

```sh
JAVA_HOME=/usr/lib/jvm/java-17-openjdk PATH=/usr/lib/jvm/java-17-openjdk/bin:$PATH \
  flutter build apk --release
```

If `mobile/android/key.properties` is absent, release builds are signed with
the debug key so local installs still work. For a real signing key, copy
`mobile/android/key.properties.example` and point it at a keystore that is
never committed. CI uses the optional repository secrets
`ANDROID_KEYSTORE_BASE64`, `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`,
and `ANDROID_KEY_PASSWORD`; without them the release workflow produces a
debug-signed APK.

## Connect

### Sign in with a pairing code

1. In the Android app, enter your server URL (for example
   `https://shelf.example.com`).
2. Tap **Sign in with code**. The app shows a 6-character code (grouped for
   reading, such as `K7M-4QX`) and opens your server's `/auth/device` page in
   the system browser. You can copy the code or reopen the browser from the
   pairing card.
3. Sign in through the server's OpenID Connect provider (for example Authelia)
   if needed, then enter the code (prefilled when the browser link includes it)
   on the approval page and approve or cancel it.
4. Return to the app. It polls until approval and signs in automatically,
   storing the session token in Android secure storage.

The Android session uses the server's `SESSION_TTL` (90 days by default) and
slides forward while the app is used, so an active device stays signed in. It
appears under **Settings → Where you're signed in** on the web, where you can
revoke it. If the server does not have SSO configured, the app reports that and
offers the personal token fallback.

### Sign in with a personal API token

1. Open **Settings → API tokens** on the web app.
2. Create a token with the `read` and `write` scopes.
3. In the Android app, enter your server URL, expand the personal API token
   option, and paste the token.
4. The app validates the token against `GET /api/v1/me` and stores both values
   in Android secure storage.

Use a trusted HTTPS certificate. Cleartext HTTP is enabled only in debug
builds for local development. With `adb reverse tcp:6270 tcp:6270`, a debug
build can reach a local server at `http://127.0.0.1:6270`.

Signing out clears the server address and sign-in from this device; theme
preference is kept. Revoke the device's session or token on the web if you
also want to end it server-side.

## What works

- Onboarding and token validation
- Shelf grid with stats, search, status filters, sort, removable advanced
  filter chips, and a "Pick for tonight" random picker
- Game detail with BGG metadata, description, shelf location/condition/notes,
  a one-tap favourite toggle, and an "Open on BoardGameGeek" link
- Shelf edits: favourite, rating, location, condition, notes
- Play timeline grouped by month, with local edit/delete and "Log again"
  (copies the lineup into a fresh local play)
- Log a play with date, location, duration, rounds, players, scores, winners,
  and notes; player names autocomplete from saved players while free text still
  works for someone new
- Players browser from Stats, with search and pull-to-refresh, opening a player
  profile with plays, wins, recent plays, first plays, preferred weight,
  per-game breakdown, head-to-head and (after three plays) win rates
- Yearly statistics, monthly chart, most played, leaderboard, weight bands,
  and shelf of shame
- Theme: system, light, or dark
- Trigger a BGG sync and watch its progress
- Camera scanner: look up games by box barcode, app QR label, or box-cover
title OCR (cover photos are also saved to the device gallery); see whether a
game is in the collection and where it is stored, link unknown barcodes to
existing games, and shelve games by scanning or choosing a location (camera
permission is requested only when the scanner opens)
- Printable/shareable QR label sheets for selected games and closet locations
- Push notifications through Firebase Cloud Messaging, configured at runtime
  from the server, enabled once on first sign-in, and switchable per device in
  Settings (turning them off is remembered as an opt-out). See
  [android-push.md](android-push.md) for the operator setup.

BoardGameGeek-origin plays are read-only in the app, matching the API. BGG
sync is read-only; the app never writes to BoardGameGeek.

## OpenTelemetry

The app exports OTLP/HTTP JSON spans for startup, screen views, API requests,
and play submission. API requests also carry a W3C `traceparent`, so server
traces link to the mobile request.

Configuration is compiled in at build time:

```sh
flutter build apk --release \
  --dart-define=OTEL_EXPORTER_OTLP_ENDPOINT=https://otlp.example.com \
  --dart-define=OTEL_EXPORTER_OTLP_HEADERS='Authorization=Bearer%20TOKEN' \
  --dart-define=OTEL_SERVICE_NAME=the-shelf-android \
  --dart-define=OTEL_SERVICE_VERSION=1.0.0
```

Headers are comma-separated `key=value` pairs, URL-decoded before use. The
endpoint may be the base URL or the full `/v1/traces` URL. Leave the endpoint
empty to disable export.

Do not bake a long-lived secret into a publicly distributed APK — anyone can
extract it. Build a private APK for authenticated OTLP, or point at a
collector that accepts the app without a secret on your network.

## Umami

```sh
flutter build apk --release \
  --dart-define=UMAMI_URL=https://umami.example.com \
  --dart-define=UMAMI_WEBSITE_ID=xxxxxxxx
```

The app sends `POST /api/send` with a strict allowlist:

| Event | Property | Allowed values |
| --- | --- | --- |
| `screen_view` | `screen` | `shelf`, `game_detail`, `plays`, `play_form`, `stats`, `players`, `player_profile`, `settings`, `onboarding` |
| `shelf_search` | `has_query` | boolean |
| `play_submitted` | `mode` | `create`, `edit` |
| `sync_started` | — | — |
| `theme_changed` | `theme` | `system`, `light`, `dark` |

Game names, notes, player names, search text, tokens, and server URLs can
never be sent. Telemetry is disabled when the dart-defines are absent.

## Development

```sh
cd mobile
flutter pub get
flutter analyze
flutter test
flutter run
```

The app uses Riverpod 3, `package:http`, `flutter_secure_storage`,
`shared_preferences`, `mobile_scanner`, `image_picker`,
`google_mlkit_text_recognition`, `pdf`, and `printing`. Source lives under
`mobile/lib/src`:

```text
api/          HTTP client and tolerant DTOs
auth/         secure storage and auth controller
screens/      onboarding, shelf, game, plays, form, stats, players, profile, settings, scanner, labels
scanner/      QR payloads, barcode normalisation, OCR title matching, label PDFs
telemetry/    OTLP/HTTP and Umami exporters
theme/        warm editorial tokens and Material 3 theme
widgets/      shared cards, covers, pickers, play rows
```

CI runs `flutter analyze`, `flutter test`, and a release APK build for changes
under `mobile/`. The main release workflow attaches
`the-shelf-<version>-android.apk` to the GitHub release.
