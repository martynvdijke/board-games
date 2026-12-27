import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/api/api_client.dart';
import 'package:shelf/src/scanner/cover_ocr.dart';

Map<String, dynamic> gameJson({
  required int id,
  required String name,
  String location = '',
  String barcode = '',
  bool owned = true,
}) => {
  'id': id,
  'name': name,
  'owned': owned,
  'location': location,
  'barcode': barcode,
  'image_url': '',
  'year': 2019,
  'min_players': 1,
  'max_players': 5,
  'min_playtime': 30,
  'max_playtime': 60,
  'weight': 2.2,
  'bgg_rank': 100,
  'total_plays': 0,
};

/// Small in-memory API double for the scanner and label screens.
class FakeShelfApi {
  FakeShelfApi(List<Map<String, dynamic>> games)
    : games = [for (final game in games) Map<String, dynamic>.of(game)];

  final List<Map<String, dynamic>> games;
  final List<Map<String, dynamic>> patches = [];
  final List<Uri> requests = [];
  int? conflictOnBarcodeForGame;

  ApiClient client() => ApiClient(
    serverUrl: 'https://shelf.test',
    token: 'bg_test',
    client: MockClient(_handle),
  );

  Future<http.Response> _handle(http.Request request) async {
    requests.add(request.url);
    final path = request.url.path;
    if (request.method == 'GET' && path == '/api/v1/games') {
      final status = request.url.queryParameters['status'];
      final barcode = request.url.queryParameters['barcode'];
      final q = request.url.queryParameters['q'];
      final limit =
          int.tryParse(request.url.queryParameters['limit'] ?? '') ?? 50;
      final offset =
          int.tryParse(request.url.queryParameters['offset'] ?? '') ?? 0;
      var matches = games;
      if (status == 'owned') {
        matches = matches.where((g) => g['owned'] == true).toList();
      }
      if (barcode != null && barcode.isNotEmpty) {
        matches = matches.where((g) => g['barcode'] == barcode).toList();
      }
      if (q != null && q.isNotEmpty) {
        final needle = q.toLowerCase();
        matches = matches
            .where((g) => g['name'].toString().toLowerCase().contains(needle))
            .toList();
      }
      final end = (offset + limit).clamp(0, matches.length);
      final page = offset >= matches.length
          ? const <Map<String, dynamic>>[]
          : matches.sublist(offset, end);
      return _json({
        'data': page,
        'pagination': {
          'total': matches.length,
          'has_more': offset + page.length < matches.length,
        },
      });
    }

    final segments = request.url.pathSegments;
    if (segments.length == 4 &&
        segments[0] == 'api' &&
        segments[1] == 'v1' &&
        segments[2] == 'games') {
      final id = int.tryParse(segments[3]);
      final index = games.indexWhere((g) => g['id'] == id);
      if (index == -1) {
        return _json({
          'error': {'message': 'Game not found.', 'code': 'not_found'},
        }, status: 404);
      }
      if (request.method == 'GET') {
        return _detail(games[index]);
      }
      if (request.method == 'PATCH') {
        final body = (jsonDecode(request.body) as Map).cast<String, dynamic>();
        patches.add(Map<String, dynamic>.of(body));
        if (body.containsKey('barcode') && conflictOnBarcodeForGame == id) {
          return _json({
            'error': {
              'message': 'That barcode is already linked to another game.',
              'code': 'conflict',
            },
          }, status: 409);
        }
        final game = Map<String, dynamic>.of(games[index]);
        if (body.containsKey('location')) {
          game['location'] = body['location'];
        }
        if (body.containsKey('barcode')) {
          game['barcode'] = body['barcode'];
        }
        games[index] = game;
        return _detail(game);
      }
    }
    return _json({
      'error': {'message': 'Not found.', 'code': 'not_found'},
    }, status: 404);
  }

  http.Response _detail(Map<String, dynamic> game) => _json({
    'data': {
      'game': game,
      'location': game['location'] ?? '',
      'barcode': game['barcode'] ?? '',
      'description': '',
    },
  });

  http.Response _json(Object body, {int status = 200}) => http.Response(
    jsonEncode(body),
    status,
    headers: {'content-type': 'application/json'},
  );
}

class FakeCoverTitleReader implements CoverTitleReader {
  FakeCoverTitleReader(this.nextText);

  String? nextText;
  int calls = 0;

  @override
  Future<String?> readTitleFromCamera() async {
    calls++;
    return nextText;
  }
}

class FakeScannerCamera extends StatelessWidget {
  const FakeScannerCamera({
    super.key,
    required this.paused,
    required this.onEmit,
  });

  final bool paused;
  final VoidCallback onEmit;

  @override
  Widget build(BuildContext context) {
    return Column(
      mainAxisAlignment: MainAxisAlignment.center,
      children: [
        Text(paused ? 'CAMERA PAUSED' : 'CAMERA LIVE'),
        TextButton(onPressed: onEmit, child: const Text('Emit test code')),
      ],
    );
  }
}
