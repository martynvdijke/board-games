import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/api/models.dart';
import 'package:shelf/src/scanner/barcode.dart';
import 'package:shelf/src/scanner/label_pdf.dart';
import 'package:shelf/src/scanner/qr_payload.dart';
import 'package:shelf/src/scanner/title_matcher.dart';

Game makeGame({int id = 1, String name = 'Wingspan', String location = ''}) =>
    Game(
      id: id,
      bggId: 100,
      name: name,
      year: 2019,
      imageUrl: '',
      bggUrl: '',
      minPlayers: 1,
      maxPlayers: 5,
      minPlaytime: 40,
      maxPlaytime: 70,
      minAge: 10,
      weight: 2.4,
      bggRating: 7.8,
      bggRank: 100,
      userRating: null,
      owned: true,
      wishlist: false,
      wantToPlay: false,
      preordered: false,
      forTrade: false,
      favorite: false,
      bggNumPlays: 0,
      localPlays: 0,
      totalPlays: 0,
      addedAt: '',
      isExpansion: false,
      notes: '',
      location: location,
    );

void main() {
  group('Shelf QR payloads', () {
    test('game payload round-trips with surrounding whitespace', () {
      final data = gameQrData(42);
      expect(data, 'shelf://game/42');
      expect(parseShelfQr('  $data\n'), const GameQrPayload(42));
    });

    test('location payload round-trips spaces, slashes and unicode', () {
      const location = 'Living Room / Shelf 2 — Ünïcode';
      final data = locationQrData(location);
      expect(data, startsWith('shelf://location/'));
      expect(data.contains(' '), isFalse);
      expect(parseShelfQr(data), const LocationQrPayload(location));
    });

    test('rejects bad payloads', () {
      for (final raw in [
        '',
        '   ',
        'https://example.com/game/1',
        'shelf://bgg/1',
        'shelf://game/0',
        'shelf://game/-3',
        'shelf://game/abc',
        'shelf://game/1/extra',
        'shelf://game/1?x=1',
        'shelf://game/1#frag',
        'shelf://location/',
        'shelf://location/%20%20',
        'not a uri at all',
      ]) {
        expect(parseShelfQr(raw), isNull, reason: raw);
      }
    });

    test('builders reject invalid inputs', () {
      expect(() => gameQrData(0), throwsArgumentError);
      expect(() => locationQrData('  '), throwsArgumentError);
    });
  });

  group('normaliseBarcode', () {
    test('trims, strips spaces/hyphens and uppercases', () {
      expect(normaliseBarcode(' 4006-389 229768 '), '4006389229768');
      expect(normaliseBarcode('tr-09'), 'TR09');
    });

    test('handles empty and separators-only input', () {
      expect(normaliseBarcode(''), '');
      expect(normaliseBarcode(' - - '), '');
    });
  });

  group('matchGameTitle', () {
    final games = [
      makeGame(id: 1, name: 'Wingspan'),
      makeGame(id: 2, name: 'Azul'),
      makeGame(id: 3, name: 'Catan'),
      makeGame(id: 4, name: 'Café International'),
    ];

    test('matches exact title case-insensitively and ranks best first', () {
      final matches = matchGameTitle('WINGSPAN\nA relaxing bird game', games);
      expect(matches, isNotEmpty);
      expect(matches.first.game.name, 'Wingspan');
      expect(matches.first.score, greaterThan(0.8));
    });

    test('matches diacritics and punctuation differences', () {
      final matches = matchGameTitle('CAFE INTERNATIONAL', games);
      expect(matches.first.game.name, 'Café International');
    });

    test('tolerates OCR noise and partial titles', () {
      final matches = matchGameTitle('C a t a n   bord game 1995', games);
      expect(matches.first.game.name, 'Catan');
    });

    test('returns nothing for unrelated text and respects limit', () {
      expect(matchGameTitle('COMPLETELY UNRELATED WORDS', games), isEmpty);
      final limited = matchGameTitle(
        'Wingspan Azul Catan',
        games,
        limit: 2,
        minScore: 0.1,
      );
      expect(limited.length, 2);
    });

    test('is deterministic for ties', () {
      final tied = [
        makeGame(id: 9, name: 'Same'),
        makeGame(id: 3, name: 'Same'),
      ];
      final first = matchGameTitle('Same', tied);
      final second = matchGameTitle('Same', tied);
      expect(first.map((m) => m.game.id), [3, 9]);
      expect(second.map((m) => m.game.id), [3, 9]);
    });
  });

  group('Labels and PDF', () {
    test('distinctLocations trims, dedupes case-insensitively and sorts', () {
      final games = [
        makeGame(id: 1, location: '  Living Room '),
        makeGame(id: 2, location: ''),
        makeGame(id: 3, location: 'living room'),
        makeGame(id: 4, location: 'Attic'),
      ];
      expect(distinctLocations(games), ['Attic', 'Living Room']);
    });

    test('buildGameLabels and buildLocationLabels build expected payloads', () {
      final games = [makeGame(id: 7, name: 'Azul', location: 'Shelf A')];
      final gameLabels = buildGameLabels(games);
      expect(gameLabels.single.qrData, 'shelf://game/7');
      expect(gameLabels.single.caption, 'Azul');
      expect(gameLabels.single.detail, 'Shelf A');

      final locationLabels = buildLocationLabels(['  Attic ', 'Attic', '']);
      expect(locationLabels.length, 1);
      expect(locationLabels.single.qrData, 'shelf://location/Attic');
      expect(locationLabels.single.caption, 'Attic');
    });

    test('buildLabelSheetPdf paginates and produces PDF bytes', () async {
      final labels = [
        for (var i = 1; i <= 30; i++)
          QrLabel(
            qrData: gameQrData(i),
            caption: 'Game $i',
            detail: i.isEven ? 'Shelf $i' : null,
          ),
      ];
      final Uint8List bytes = await buildLabelSheetPdf(
        labels,
        title: 'My Shelf',
      );
      expect(bytes.length, greaterThan(1000));
      expect(String.fromCharCodes(bytes.take(4)), '%PDF');

      final empty = await buildLabelSheetPdf(const []);
      expect(String.fromCharCodes(empty.take(4)), '%PDF');
    });
  });
}
