## ADDED Requirements

### Requirement: The scanner SHALL identify games from camera input

The Android app SHALL provide a scanner entry point that identifies a game from
an EAN/UPC barcode, an app-generated game QR label, a location QR label, or a
box-cover photo using on-device title OCR.

#### Scenario: Barcode lookup
- **WHEN** the user scans a barcode linked to a game in the collection
- **THEN** the app shows that game with its cover, collection status, and current location

#### Scenario: QR game label
- **WHEN** the user scans a QR label encoding `shelf://game/<id>` for a game on the shelf
- **THEN** the app shows that game and its location without requiring network image upload

#### Scenario: Location QR label
- **WHEN** the user scans a QR label encoding `shelf://location/<text>`
- **THEN** the app shows that location and the games stored there, or selects that location in Shelve mode

#### Scenario: Cover photo OCR
- **WHEN** the user takes a photo of a game box cover
- **THEN** the app reads text on-device, shows the most likely owned games as candidates with their locations, and falls back to manual search when confidence is low

#### Scenario: Camera denied or unavailable
- **WHEN** camera permission is denied or no camera is available
- **THEN** the scanner explains the problem and remains usable through collection search and QR label generation without prompting on app launch

### Requirement: The scanner SHALL report collection and closet location

After identifying a game, the scanner SHALL show whether it is in the user's
collection and its current free-text location, with actions to open the game or
edit the location.

#### Scenario: In collection with location
- **WHEN** the identified game has a saved location
- **THEN** the result displays that location prominently

#### Scenario: In collection without location
- **WHEN** the identified game has no saved location
- **THEN** the result offers to add one

#### Scenario: Edit location from result
- **WHEN** the user edits the location from a scan result
- **THEN** the app saves the new location through the existing game update path and reflects it in the result

### Requirement: Unknown barcodes SHALL be linkable to existing games

When a scanned barcode does not resolve to a game in the collection, the app
SHALL let the user search the collection and link the barcode to an existing
game, storing the link server-side for later scans.

#### Scenario: Link unknown barcode
- **WHEN** the user chooses a game from collection search for an unknown barcode
- **THEN** the app saves the barcode on that game and future scans resolve directly

#### Scenario: Duplicate barcode
- **WHEN** the scanned barcode is already linked to another game
- **THEN** the app reports the conflict and does not overwrite the existing link

#### Scenario: Link fails
- **WHEN** the server request to save the barcode fails
- **THEN** the app keeps the scan available with an error and retry action

### Requirement: The app SHALL support shelving games

The app SHALL provide a Shelve mode that identifies a game first, then records
its location from a location QR label, existing location suggestion, or typed
text, and allows continuing with the next game.

#### Scenario: Shelve a game
- **WHEN** the user identifies a game and chooses or scans a location
- **THEN** the app saves the location to that game and confirms the saved result

#### Scenario: Continue shelving
- **WHEN** a game has been shelved
- **THEN** the app resets the flow for the next game without leaving the screen

### Requirement: The app SHALL generate printable QR labels

The Android app SHALL generate printable/shareable A4 PDF label sheets for
selected games and closet locations.

#### Scenario: Game labels
- **WHEN** the user selects games and exports labels
- **THEN** the PDF contains a QR code encoding `shelf://game/<id>` and a readable game caption for each selected game

#### Scenario: Location labels
- **WHEN** the user selects existing or custom locations and exports labels
- **THEN** the PDF contains a QR code encoding `shelf://location/<encoded text>` and a readable location caption

#### Scenario: Print or share
- **WHEN** the label sheet is ready
- **THEN** the user can open the Android print dialog or share the PDF
