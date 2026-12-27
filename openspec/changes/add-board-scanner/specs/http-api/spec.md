## ADDED Requirements

### Requirement: Game payloads SHALL expose shelf location and barcode

Game list and detail payloads SHALL include the authenticated user's free-text
`location` and stored `barcode` for that game.

#### Scenario: List cards include shelf fields
- **WHEN** a client lists games
- **THEN** each game includes `location` and `barcode` values from that user's shelf record

#### Scenario: Detail includes shelf fields
- **WHEN** a client fetches a game detail
- **THEN** the response includes `location` and `barcode`

### Requirement: Games SHALL be filterable by barcode

`GET /api/v1/games` SHALL accept an exact `barcode` query filter scoped to the
authenticated user.

#### Scenario: Barcode match
- **WHEN** a client requests games with a `barcode` query parameter matching a linked game
- **THEN** only that user's matching game is returned

#### Scenario: Barcode miss
- **WHEN** no game for that user has the requested barcode
- **THEN** the response is an empty data list

### Requirement: Barcodes SHALL be settable and clearable per game

`PATCH /api/v1/games/{id}` SHALL accept `barcode` to set a per-user barcode and
`clear_barcode` to remove it, rejecting reuse of a barcode already linked to
another game for the same user.

#### Scenario: Set barcode
- **WHEN** a client patches a game with a valid unused barcode
- **THEN** the barcode is stored and returned on the updated game

#### Scenario: Clear barcode
- **WHEN** a client patches a game with `clear_barcode: true`
- **THEN** the stored barcode is removed

#### Scenario: Duplicate barcode
- **WHEN** a client tries to store a barcode already linked to another game for the same user
- **THEN** the API returns HTTP 409 with a deterministic conflict error and leaves both games unchanged
