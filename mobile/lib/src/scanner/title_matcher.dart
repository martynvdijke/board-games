import '../api/models.dart';

/// A game title match against OCR text, with a score in `0..1`.
class GameTitleMatch {
  const GameTitleMatch({required this.game, required this.score});

  final Game game;
  final double score;
}

const Map<String, String> _diacritics = {
  'à': 'a',
  'á': 'a',
  'â': 'a',
  'ã': 'a',
  'ä': 'a',
  'å': 'a',
  'ā': 'a',
  'ă': 'a',
  'ą': 'a',
  'æ': 'ae',
  'ç': 'c',
  'ć': 'c',
  'č': 'c',
  'ď': 'd',
  'đ': 'd',
  'è': 'e',
  'é': 'e',
  'ê': 'e',
  'ë': 'e',
  'ē': 'e',
  'ĕ': 'e',
  'ė': 'e',
  'ę': 'e',
  'ě': 'e',
  'ğ': 'g',
  'ĝ': 'g',
  'ġ': 'g',
  'ģ': 'g',
  'ĥ': 'h',
  'ħ': 'h',
  'ì': 'i',
  'í': 'i',
  'î': 'i',
  'ï': 'i',
  'ĩ': 'i',
  'ī': 'i',
  'ĭ': 'i',
  'į': 'i',
  'ı': 'i',
  'ĵ': 'j',
  'ķ': 'k',
  'ĺ': 'l',
  'ļ': 'l',
  'ľ': 'l',
  'ł': 'l',
  'ñ': 'n',
  'ń': 'n',
  'ņ': 'n',
  'ň': 'n',
  'ò': 'o',
  'ó': 'o',
  'ô': 'o',
  'õ': 'o',
  'ö': 'o',
  'ø': 'o',
  'ō': 'o',
  'ŏ': 'o',
  'ő': 'o',
  'œ': 'oe',
  'ŕ': 'r',
  'ŗ': 'r',
  'ř': 'r',
  'ś': 's',
  'ŝ': 's',
  'ş': 's',
  'š': 's',
  'ß': 'ss',
  'ţ': 't',
  'ť': 't',
  'ŧ': 't',
  'ù': 'u',
  'ú': 'u',
  'û': 'u',
  'ü': 'u',
  'ũ': 'u',
  'ū': 'u',
  'ŭ': 'u',
  'ů': 'u',
  'ű': 'u',
  'ų': 'u',
  'ŵ': 'w',
  'ý': 'y',
  'ÿ': 'y',
  'ŷ': 'y',
  'ź': 'z',
  'ż': 'z',
  'ž': 'z',
  'þ': 'th',
};

/// Lowercases, strips diacritics and replaces punctuation with spaces.
String _normalise(String input) {
  final buffer = StringBuffer();
  for (final rune in input.toLowerCase().runes) {
    final char = String.fromCharCode(rune);
    if (char.codeUnitAt(0) >= 0x0300 && char.codeUnitAt(0) <= 0x036f) {
      continue; // combining diacritical marks
    }
    final mapped = _diacritics[char] ?? char;
    buffer.write(mapped);
  }
  return buffer
      .toString()
      .replaceAll(RegExp(r'[^a-z0-9]+'), ' ')
      .trim()
      .replaceAll(RegExp(r'\s+'), ' ');
}

List<String> _tokens(String normalised) {
  if (normalised.isEmpty) return const [];
  final raw = normalised.split(' ');
  final result = <String>[];
  final run = StringBuffer();
  void flushRun() {
    if (run.isNotEmpty) {
      result.add(run.toString());
      run.clear();
    }
  }

  for (final token in raw) {
    // OCR often returns letter-spaced words ("C a t a n"); join runs of
    // single-character tokens back into one word.
    if (token.length == 1) {
      run.write(token);
    } else {
      flushRun();
      result.add(token);
    }
  }
  flushRun();
  return result;
}

/// Dice coefficient over character bigrams, in `0..1`.
double _dice(String a, String b) {
  if (a.isEmpty || b.isEmpty) return 0;
  if (a == b) return 1;
  if (a.length < 2 || b.length < 2) {
    return a == b ? 1 : 0;
  }
  final counts = <String, int>{};
  for (var i = 0; i < a.length - 1; i++) {
    final gram = a.substring(i, i + 2);
    counts[gram] = (counts[gram] ?? 0) + 1;
  }
  var overlap = 0;
  for (var i = 0; i < b.length - 1; i++) {
    final gram = b.substring(i, i + 2);
    final remaining = counts[gram] ?? 0;
    if (remaining > 0) {
      overlap++;
      counts[gram] = remaining - 1;
    }
  }
  return (2 * overlap) / ((a.length - 1) + (b.length - 1));
}

bool _tokenMatches(String titleToken, String ocrToken) {
  if (titleToken == ocrToken) return true;
  if (titleToken.length < 3 || ocrToken.length < 3) return false;
  return _dice(titleToken, ocrToken) >= 0.78;
}

double _scoreAgainst(String titleNorm, List<String> titleTokens, String text) {
  final lineTokens = _tokens(text);
  if (lineTokens.isEmpty || titleTokens.isEmpty) return 0;
  var matched = 0;
  for (final token in titleTokens) {
    if (lineTokens.any((lineToken) => _tokenMatches(token, lineToken))) {
      matched++;
    }
  }
  final coverage = matched / titleTokens.length;
  final fuzzy = _dice(titleNorm, text);
  return coverage * 0.55 + fuzzy * 0.45;
}

/// Matches OCR text (typically text recognised from a game box cover) against
/// the shelf's games, returning the best [limit] matches with score >=
/// [minScore], ordered by descending score (ties by name, then id).
List<GameTitleMatch> matchGameTitle(
  String ocrText,
  List<Game> games, {
  int limit = 3,
  double minScore = 0.35,
}) {
  if (limit <= 0 || games.isEmpty) return const [];
  final normalisedOcr = _normalise(ocrText);
  if (normalisedOcr.isEmpty) return const [];
  final lines = ocrText
      .split(RegExp(r'[\r\n]+'))
      .map(_normalise)
      .where((line) => line.isNotEmpty)
      .toList();

  final matches = <GameTitleMatch>[];
  for (final game in games) {
    final titleNorm = _normalise(game.name);
    if (titleNorm.isEmpty) continue;
    final titleTokens = _tokens(titleNorm);
    var best = _scoreAgainst(titleNorm, titleTokens, normalisedOcr);
    for (final line in lines) {
      final score = _scoreAgainst(titleNorm, titleTokens, line);
      if (score > best) best = score;
    }
    final clamped = best.clamp(0.0, 1.0).toDouble();
    if (clamped >= minScore) {
      matches.add(GameTitleMatch(game: game, score: clamped));
    }
  }
  matches.sort((a, b) {
    final byScore = b.score.compareTo(a.score);
    if (byScore != 0) return byScore;
    final byName = a.game.name.toLowerCase().compareTo(
      b.game.name.toLowerCase(),
    );
    if (byName != 0) return byName;
    return a.game.id.compareTo(b.game.id);
  });
  return matches.length > limit ? matches.sublist(0, limit) : matches;
}
