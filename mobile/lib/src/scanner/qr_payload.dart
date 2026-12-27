/// Typed payloads encoded in the shelf's printed QR labels.
///
/// The URI scheme is intentionally app-private:
/// - `shelf://game/<id>` identifies a game on the shelf.
/// - `shelf://location/<percent-encoded location>` identifies a physical
///   storage location (spaces, slashes and unicode are percent-encoded).
sealed class ShelfQrPayload {
  const ShelfQrPayload();
}

/// A QR code pointing at a game by its shelf id.
class GameQrPayload extends ShelfQrPayload {
  const GameQrPayload(this.gameId);

  final int gameId;

  @override
  bool operator ==(Object other) =>
      other is GameQrPayload && other.gameId == gameId;

  @override
  int get hashCode => gameId.hashCode;

  @override
  String toString() => 'GameQrPayload($gameId)';
}

/// A QR code pointing at a physical storage location.
class LocationQrPayload extends ShelfQrPayload {
  const LocationQrPayload(this.location);

  final String location;

  @override
  bool operator ==(Object other) =>
      other is LocationQrPayload && other.location == location;

  @override
  int get hashCode => location.hashCode;

  @override
  String toString() => 'LocationQrPayload($location)';
}

/// Builds the QR payload for a game id. Throws [ArgumentError] for ids below 1.
String gameQrData(int gameId) {
  if (gameId < 1) {
    throw ArgumentError.value(gameId, 'gameId', 'must be a positive integer');
  }
  return 'shelf://game/$gameId';
}

/// Builds the QR payload for a location, percent-encoding unsafe characters.
String locationQrData(String location) {
  final trimmed = location.trim();
  if (trimmed.isEmpty) {
    throw ArgumentError.value(location, 'location', 'must not be empty');
  }
  return 'shelf://location/${Uri.encodeComponent(trimmed)}';
}

final RegExp _digits = RegExp(r'^[0-9]+$');

/// Parses a shelf QR payload, tolerating surrounding whitespace.
///
/// Returns `null` for anything that is not a valid `shelf://game/<id>` or
/// `shelf://location/<location>` URI (unknown scheme/host, non-positive or
/// non-numeric ids, empty locations, query strings, fragments or extra path
/// segments).
ShelfQrPayload? parseShelfQr(String raw) {
  final text = raw.trim();
  if (text.isEmpty) return null;
  final Uri uri;
  try {
    uri = Uri.parse(text);
  } catch (_) {
    return null;
  }
  if (uri.scheme.toLowerCase() != 'shelf') return null;
  if (uri.hasQuery || uri.hasFragment) return null;
  if (uri.userInfo.isNotEmpty || uri.hasPort) return null;
  final segments = uri.pathSegments;
  if (segments.length != 1) return null;
  final segment = segments.single;
  switch (uri.host.toLowerCase()) {
    case 'game':
      if (!_digits.hasMatch(segment)) return null;
      final id = int.tryParse(segment);
      if (id == null || id < 1) return null;
      return GameQrPayload(id);
    case 'location':
      if (segment.trim().isEmpty) return null;
      return LocationQrPayload(segment);
    default:
      return null;
  }
}
