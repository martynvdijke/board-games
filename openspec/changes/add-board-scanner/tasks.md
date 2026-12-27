## 1. API and shelf storage

- [x] 1.1 Add migration `0015_game_barcode.sql` with `user_games.barcode` and a per-user partial unique index
- [x] 1.2 Include `location` and `barcode` on collection cards and game detail JSON
- [x] 1.3 Add exact `barcode` filtering to `GET /api/v1/games`
- [x] 1.4 Accept `barcode` and `clear_barcode` in `PATCH /api/v1/games/{id}` with a `409` conflict on duplicate codes
- [x] 1.5 Preserve barcode across BoardGameGeek resyncs and add Go collection/API tests
- [x] 1.6 Update `docs/api.md` and `internal/api/openapi.json`

## 2. Android data and scanner foundation

- [x] 2.1 Add scanning, photo, OCR, PDF, and printing dependencies; raise `minSdk` to 24 and add camera permission/feature declarations
- [x] 2.2 Extend Flutter models and API client for `location`, `barcode`, barcode filter, and barcode patch/clear
- [x] 2.3 Implement QR payload encode/parse for `shelf://game/<id>` and `shelf://location/<text>`
- [x] 2.4 Implement barcode normalisation, fuzzy OCR title matching, and label PDF/selection helpers
- [x] 2.5 Implement the testable cover-photo OCR adapter
- [x] 2.6 Add unit tests for scanner primitives and API client/model changes

## 3. Scanner UI

- [x] 3.1 Add a Shelf entry point and Scanner screen with Lookup and Shelve modes
- [x] 3.2 Show in-collection status and current location with open/edit actions
- [x] 3.3 Offer collection search to link an unmatched barcode, including duplicate conflict handling
- [x] 3.4 Implement shelving flow: identify game, scan/choose location, save, continue
- [x] 3.5 Handle location QR labels, OCR candidate results, not-found states, and camera permission denial fallback
- [x] 3.6 Add widget/unit tests for scanner result/fallback logic where plugin adapters can be faked

## 4. QR labels and documentation

- [x] 4.1 Add QR labels screen for selected games and locations with custom location input
- [x] 4.2 Generate paginated A4 label sheets and wire print/share PDF actions
- [x] 4.3 Update `docs/mobile.md` and `docs/play-store.md` for camera use and Android 7 minimum
- [x] 4.4 Verify with `go test`, `go vet`, Flutter analyze/tests, and relevant app checks
