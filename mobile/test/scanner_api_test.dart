import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/api/api_client.dart';
import 'package:shelf/src/api/models.dart';

void main() {
  test('Game tolerates location and barcode fields and defaults empty', () {
    final withFields = Game.fromJson({
      'id': 5,
      'name': 'Azul',
      'location': 'Living Room',
      'barcode': '4006389229768',
    });
    expect(withFields.location, 'Living Room');
    expect(withFields.barcode, '4006389229768');

    final missing = Game.fromJson({'id': 6, 'name': 'Catan'});
    expect(missing.location, '');
    expect(missing.barcode, '');
  });

  test('GameDetail exposes location and tolerant barcode', () {
    final detail = GameDetail.fromJson({
      'game': {'id': 5, 'name': 'Azul'},
      'location': 'Attic',
      'barcode': '0123456789012',
    });
    expect(detail.location, 'Attic');
    expect(detail.barcode, '0123456789012');

    final missing = GameDetail.fromJson({
      'game': {'id': 5, 'name': 'Azul'},
    });
    expect(missing.location, '');
    expect(missing.barcode, '');
  });

  test('games sends barcode query param when non-empty', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'data': [],
            'pagination': {'total': 0, 'has_more': false},
          }),
          200,
        );
      }),
    );

    await client.games(barcode: ' 4006389229768 ');
    expect(captured.url.queryParameters['barcode'], '4006389229768');

    await client.games();
    expect(captured.url.queryParameters.containsKey('barcode'), isFalse);
  });

  test('patchGame forwards barcode and clear_barcode untouched', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'data': {
              'game': {'id': 5, 'name': 'Azul'},
              'barcode': '',
            },
          }),
          200,
        );
      }),
    );

    final detail = await client.patchGame(5, {
      'clear_barcode': true,
      'location': 'Shelf B',
    });
    expect(captured.method, 'PATCH');
    final body = jsonDecode(captured.body) as Map<String, dynamic>;
    expect(body['clear_barcode'], isTrue);
    expect(body['location'], 'Shelf B');
    expect(detail.barcode, '');
    expect(detail.game.name, 'Azul');
  });
}
