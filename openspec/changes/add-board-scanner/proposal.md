## Why

Board games are stored in closets, shelves, and bins, and checking whether a
box is already in the collection or finding where it lives means searching and
opening records one by one. The Android companion already sits in the room with
the games and has a camera; it should answer "is this in my collection, and
where does it go back?" directly from the box or a printed label.

## What Changes

- Add an Android scanner screen with **Lookup** and **Shelve** modes.
- Identify games from a printed EAN/UPC box barcode, an app-generated QR label,
  or a box-cover photo using on-device title OCR and fuzzy matching against the
  owned collection.
- Show whether a scanned game is in the collection and its existing free-text
  closet location, with actions to open or edit the game.
- Let an unknown barcode be linked to an existing collection game through
  manual search. Store the barcode on that user's shelf record so future scans
  resolve immediately, with a deterministic conflict if the code already
  belongs to another game.
- Add a shelving flow: identify a game, then scan a location QR label or
  choose/type the location, save it, and continue scanning.
- Generate printable/shareable QR label sheets for selected games and for
  closet locations. Location QR labels select or display the free-text
  location without introducing a structured location hierarchy.
- Extend the game API and list cards with `location` and `barcode`, barcode
  filtering, and barcode updates/clearing.
- Raise the Android minimum SDK from 23 to 24 for the camera photo picker,
  declare camera access, and keep scanner entry points usable without camera
  permission.

### Non-goals

- Adding games that are not in the collection from an unknown scan.
- Web camera scanning or visual cover-art recognition.
- Server-side OCR or image recognition.
- Structured closet rooms/shelves/bins; `user_games.location` stays free text.
- Offline collection browsing beyond the currently loaded scanner data.

## Capabilities

### New Capabilities

- `mobile-scanner`: Android lookup and shelving flows, barcode/QR/OCR
  recognition, QR label sheet export, camera permission fallback, and result
  states.

### Modified Capabilities

- `http-api`: Game list/detail payloads include `location` and `barcode`;
  `GET /games` filters by `barcode`; `PATCH /games/{id}` sets/clears a
  per-user barcode with a conflict on reuse.

## Impact

- New migration: `user_games.barcode` with a per-user partial unique index.
- `internal/collection`: card fields, filters, list/get queries, updates, and
  sync preservation of local barcode.
- `internal/api`: JSON fields, barcode filter, PATCH validation/conflict,
  OpenAPI and API docs.
- `mobile/`: Android `minSdk` 24, camera permission, scanning/OCR/PDF
  dependencies, scanner and label screens, API models/client, tests.
- `docs/mobile.md`, `docs/play-store.md`: camera capability and Android version
  documentation.
- No web UI or BoardGameGeek writeback changes.
