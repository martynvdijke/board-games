import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/api/api_client.dart';

Map<String, dynamic> playerSummaryJson({
  required int id,
  required String name,
  int plays = 0,
  int wins = 0,
  String lastPlayedAt = '',
  List<String> aliases = const [],
}) => {
  'id': id,
  'name': name,
  'plays': plays,
  'wins': wins,
  'last_played_at': lastPlayedAt,
  'aliases': aliases,
};

Map<String, dynamic> playerProfileJson({
  required int id,
  required String name,
  List<String> aliases = const [],
  int totalPlays = 0,
  int wins = 0,
  double? winRate,
  bool? showRates,
  int firstPlays = 0,
  String lastPlayedAt = '',
  String preferredWeight = '',
  List<Map<String, dynamic>> perGame = const [],
  List<Map<String, dynamic>> headToHead = const [],
  List<Map<String, dynamic>> recentPlays = const [],
}) => {
  'id': id,
  'name': name,
  'aliases': aliases,
  'total_plays': totalPlays,
  'wins': wins,
  'win_rate': winRate ?? (totalPlays > 0 ? wins / totalPlays : 0),
  'show_rates': showRates ?? totalPlays >= 3,
  'first_plays': firstPlays,
  'last_played_at': lastPlayedAt,
  'preferred_weight': preferredWeight,
  'per_game': perGame,
  'head_to_head': headToHead,
  'recent_plays': recentPlays,
};

Map<String, dynamic> playerGameJson({int id = 1, String name = 'Wingspan'}) => {
  'id': id,
  'bgg_id': 1000 + id,
  'name': name,
  'owned': true,
  'image_url': '',
  'year': 2019,
  'min_players': 1,
  'max_players': 5,
  'min_playtime': 40,
  'max_playtime': 70,
  'weight': 2.4,
  'bgg_rank': 25,
  'total_plays': 0,
};

/// In-memory API double for the player profiles feature.
class FakePlayersApi {
  FakePlayersApi({
    List<Map<String, dynamic>> summaries = const [],
    List<Map<String, dynamic>> profiles = const [],
  }) : summaries = [
         for (final entry in summaries) Map<String, dynamic>.of(entry),
       ],
       profiles = [
         for (final entry in profiles) Map<String, dynamic>.of(entry),
       ];

  final List<Map<String, dynamic>> summaries;
  final List<Map<String, dynamic>> profiles;
  final List<Uri> requests = [];
  final List<Map<String, dynamic>> createdPlays = [];
  final List<Map<String, dynamic>> merges = [];
  bool failPlayers = false;
  bool failProfile = false;

  ApiClient client() => ApiClient(
    serverUrl: 'https://shelf.test',
    token: 'bg_test',
    client: MockClient(_handle),
  );

  Future<http.Response> _handle(http.Request request) async {
    requests.add(request.url);
    final path = request.url.path;
    final segments = request.url.pathSegments;

    if (request.method == 'GET' && path == '/api/v1/players') {
      if (failPlayers) return _error(500, 'Could not load players.');
      final query = (request.url.queryParameters['q'] ?? '')
          .trim()
          .toLowerCase();
      final requestedLimit =
          int.tryParse(request.url.queryParameters['limit'] ?? '') ?? 10;
      final limit = requestedLimit <= 0 || requestedLimit > 10
          ? 10
          : requestedLimit;
      final matches = summaries
          .where((player) {
            if (query.isEmpty) return true;
            final name = (player['name'] ?? '').toString().toLowerCase();
            if (name.contains(query)) return true;
            final aliases = player['aliases'];
            return aliases is List &&
                aliases.any(
                  (alias) => alias.toString().toLowerCase().contains(query),
                );
          })
          .take(limit)
          .toList();
      return _json({'players': matches});
    }

    if (segments.length == 4 &&
        segments[0] == 'api' &&
        segments[1] == 'v1' &&
        segments[2] == 'players' &&
        segments[3] == 'merge' &&
        request.method == 'POST') {
      final body = (jsonDecode(request.body) as Map).cast<String, dynamic>();
      merges.add(body);
      return _json({
        'merged': true,
        'source_id': body['source_id'],
        'target_id': body['target_id'],
      });
    }

    if (segments.length == 4 &&
        segments[0] == 'api' &&
        segments[1] == 'v1' &&
        segments[2] == 'players' &&
        request.method == 'GET') {
      if (failProfile) return _error(500, 'Could not load this player.');
      final id = int.tryParse(segments[3]);
      final index = profiles.indexWhere((profile) => profile['id'] == id);
      if (index == -1) return _error(404, 'Player not found.');
      return _json({'player': profiles[index]});
    }

    if (request.method == 'POST' && path == '/api/v1/plays') {
      final body = (jsonDecode(request.body) as Map).cast<String, dynamic>();
      createdPlays.add(body);
      final id = createdPlays.length;
      return _json({
        'data': {
          'id': id,
          'game_id': body['game_id'],
          'game_name': 'Wingspan',
          'played_at': body['played_at'],
          'origin': 'local',
          'players': body['players'],
          'created_at': '2026-12-29T10:00:00Z',
          'updated_at': '2026-12-29T10:00:00Z',
        },
      }, status: 201);
    }

    return _error(404, 'Not found.');
  }

  http.Response _error(int status, String message) => _json({
    'error': {'message': message, 'code': 'request_failed'},
  }, status: status);

  http.Response _json(Object body, {int status = 200}) => http.Response(
    jsonEncode(body),
    status,
    headers: {'content-type': 'application/json'},
  );
}
