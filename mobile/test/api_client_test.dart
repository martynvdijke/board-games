import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/api/api_client.dart';
import 'package:shelf/src/api/api_exception.dart';
import 'package:shelf/src/api/models.dart';

void main() {
  test('games sends filters, bearer auth, and W3C trace context', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com/api/v1/',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'data': [
              {
                'id': 1,
                'name': 'Wingspan',
                'year': 2019,
                'total_plays': 4,
                'min_players': 1,
                'max_players': 5,
              },
            ],
            'pagination': {
              'limit': 25,
              'offset': 0,
              'total': 1,
              'has_more': false,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    final page = await client.games(
      query: 'wing',
      status: 'unplayed',
      sort: 'cost_play',
      limit: 25,
      players: 4,
      maxPlaytime: 90,
      minWeight: 2.0,
      maxWeight: 3.5,
      category: 'Strategy Games',
      mechanic: 'Dice Rolling',
    );

    expect(page.items.single.name, 'Wingspan');
    expect(page.total, 1);
    expect(captured.headers['Authorization'], 'Bearer bg_test');
    expect(
      captured.headers['traceparent'],
      matches(RegExp(r'^00-[0-9a-f]{32}-[0-9a-f]{16}-01$')),
    );
    expect(captured.url.path, '/api/v1/games');
    expect(captured.url.queryParameters['q'], 'wing');
    expect(captured.url.queryParameters['status'], 'unplayed');
    expect(captured.url.queryParameters['sort'], 'cost_play');
    expect(captured.url.queryParameters['limit'], '25');
    expect(captured.url.queryParameters['players'], '4');
    expect(captured.url.queryParameters['max_playtime'], '90');
    expect(captured.url.queryParameters['min_weight'], '2.0');
    expect(captured.url.queryParameters['max_weight'], '3.5');
    expect(captured.url.queryParameters['category'], 'Strategy Games');
    expect(captured.url.queryParameters['mechanic'], 'Dice Rolling');
  });

  test('error envelope becomes a typed exception', () async {
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'error': {
              'code': 'validation_failed',
              'message': 'That play could not be saved.',
              'fields': {'played_at': 'Use YYYY-MM-DD.'},
            },
          }),
          422,
        ),
      ),
    );

    await expectLater(
      client.createPlay(const PlayInput(gameId: 1, playedAt: 'bad')),
      throwsA(
        isA<ApiException>()
            .having((e) => e.statusCode, 'statusCode', 422)
            .having((e) => e.code, 'code', 'validation_failed')
            .having(
              (e) => e.fields['played_at'],
              'field hint',
              'Use YYYY-MM-DD.',
            ),
      ),
    );
  });

  test(
    'fetchAuthConfig parses an enabled demo without sending a token',
    () async {
      late http.Request captured;
      final config = await ApiClient.fetchAuthConfig(
        'shelf.example.com/api/v1/',
        client: MockClient((request) async {
          captured = request;
          return http.Response(
            jsonEncode({
              'data': {
                'demo': {
                  'enabled': true,
                  'email': 'demo@theshelf.local',
                  'name': 'Shelf Demo',
                  'token': 'bg_demo_token',
                },
              },
            }),
            200,
            headers: {'content-type': 'application/json'},
          );
        }),
      );

      expect(config.demo.enabled, isTrue);
      expect(config.demo.email, 'demo@theshelf.local');
      expect(config.demo.name, 'Shelf Demo');
      expect(config.demo.token, 'bg_demo_token');
      expect(config.demo.hasToken, isTrue);
      expect(captured.method, 'GET');
      expect(
        captured.url.toString(),
        'https://shelf.example.com/api/v1/auth/config',
      );
      expect(captured.headers.containsKey('Authorization'), isFalse);
    },
  );

  test('fetchAuthConfig tolerates disabled and missing fields', () async {
    final config = await ApiClient.fetchAuthConfig(
      'https://shelf.example.com',
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'data': {
              'demo': {'enabled': false},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        ),
      ),
    );

    expect(config.demo.enabled, isFalse);
    expect(config.demo.email, isEmpty);
    expect(config.demo.name, isEmpty);
    expect(config.demo.token, isEmpty);
    expect(config.demo.hasToken, isFalse);
  });

  test('fetchAuthConfig maps an error envelope to ApiException', () async {
    await expectLater(
      ApiClient.fetchAuthConfig(
        'https://shelf.example.com',
        client: MockClient(
          (_) async => http.Response(
            jsonEncode({
              'error': {
                'code': 'not_found',
                'message': 'Auth config is unavailable.',
              },
            }),
            404,
          ),
        ),
      ),
      throwsA(
        isA<ApiException>()
            .having((e) => e.statusCode, 'statusCode', 404)
            .having((e) => e.code, 'code', 'not_found')
            .having((e) => e.message, 'message', 'Auth config is unavailable.'),
      ),
    );
  });

  test('deleteAccount sends DELETE /me with the bearer token', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'data': {'deleted': true},
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    await client.deleteAccount();

    expect(captured.method, 'DELETE');
    expect(captured.url.path, '/api/v1/me');
    expect(captured.headers['Authorization'], 'Bearer bg_test');
  });

  test('startDeviceAuth posts device name without Authorization', () async {
    late http.Request captured;
    final start = await ApiClient.startDeviceAuth(
      'shelf.example.com/api/v1/',
      deviceName: 'The Shelf Android',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'data': {
              'device_code': 'dev-1',
              'user_code': 'ABCD-EFGH',
              'verification_uri': 'https://shelf.example.com/auth/device',
              'verification_uri_complete':
                  'https://shelf.example.com/auth/device?code=ABCD-EFGH',
              'expires_in': 600,
              'interval': 2,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    expect(captured.method, 'POST');
    expect(
      captured.url.toString(),
      'https://shelf.example.com/api/v1/auth/device/start',
    );
    expect(captured.headers['content-type'], contains('application/json'));
    expect(captured.headers.containsKey('Authorization'), isFalse);
    expect(
      captured.headers['traceparent'],
      matches(RegExp(r'^00-[0-9a-f]{32}-[0-9a-f]{16}-01$')),
    );
    expect(jsonDecode(captured.body), {'device_name': 'The Shelf Android'});
    expect(start.deviceCode, 'dev-1');
    expect(start.userCode, 'ABCD-EFGH');
    expect(start.expiresIn, 600);
    expect(start.interval, 2);
  });

  test('startDeviceAuth maps error envelope to ApiException', () async {
    await expectLater(
      ApiClient.startDeviceAuth(
        'https://shelf.example.com',
        client: MockClient(
          (_) async => http.Response(
            jsonEncode({
              'error': {
                'code': 'sso_disabled',
                'message': 'SSO is not configured.',
              },
            }),
            400,
          ),
        ),
      ),
      throwsA(
        isA<ApiException>()
            .having((e) => e.statusCode, 'statusCode', 400)
            .having((e) => e.code, 'code', 'sso_disabled')
            .having((e) => e.message, 'message', 'SSO is not configured.'),
      ),
    );
  });

  test('pollDeviceAuth preserves pending error code', () async {
    late http.Request captured;
    await expectLater(
      ApiClient.pollDeviceAuth(
        'https://shelf.example.com',
        'dev-1',
        client: MockClient((request) async {
          captured = request;
          return http.Response(
            jsonEncode({
              'error': {
                'code': 'authorization_pending',
                'message': 'Waiting for approval.',
              },
            }),
            400,
            headers: {'content-type': 'application/json'},
          );
        }),
      ),
      throwsA(
        isA<ApiException>()
            .having((e) => e.statusCode, 'statusCode', 400)
            .having((e) => e.code, 'code', 'authorization_pending')
            .having((e) => e.message, 'message', 'Waiting for approval.'),
      ),
    );
    expect(captured.method, 'POST');
    expect(
      captured.url.toString(),
      'https://shelf.example.com/api/v1/auth/device/token',
    );
    expect(captured.headers.containsKey('Authorization'), isFalse);
    expect(jsonDecode(captured.body), {'device_code': 'dev-1'});
  });

  test('pollDeviceAuth returns token when approved', () async {
    final token = await ApiClient.pollDeviceAuth(
      'https://shelf.example.com',
      'dev-1',
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'data': {
              'token': 'bg_sso_token',
              'token_type': 'Bearer',
              'expires_in': 7776000,
              'user': {'id': 'u1', 'email': 'a@b.c', 'name': 'Alex'},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        ),
      ),
    );
    expect(token, 'bg_sso_token');
  });

  test('pollDeviceAuth rejects an empty token', () async {
    await expectLater(
      ApiClient.pollDeviceAuth(
        'https://shelf.example.com',
        'dev-1',
        client: MockClient(
          (_) async => http.Response(
            jsonEncode({
              'data': {'token': ''},
            }),
            200,
            headers: {'content-type': 'application/json'},
          ),
        ),
      ),
      throwsA(
        isA<ApiException>().having(
          (e) => e.message,
          'message',
          'The server returned no sign-in token.',
        ),
      ),
    );
  });

  test('players sends encoded query and limit and parses summaries', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'players': [
              {
                'id': 7,
                'name': 'Thomas',
                'plays': 12,
                'wins': 5,
                'last_played_at': '2026-10-20',
                'aliases': ['Thomas', 'Tom'],
              },
            ],
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    final players = await client.players(query: ' Tom & Co ', limit: 6);

    expect(captured.method, 'GET');
    expect(captured.url.path, '/api/v1/players');
    expect(captured.url.queryParameters['q'], 'Tom & Co');
    expect(captured.url.queryParameters['limit'], '6');
    expect(captured.headers['Authorization'], 'Bearer bg_test');
    expect(players, hasLength(1));
    expect(players.single.id, 7);
    expect(players.single.name, 'Thomas');
    expect(players.single.plays, 12);
    expect(players.single.wins, 5);
    expect(players.single.lastPlayedAt, '2026-10-20');
    expect(players.single.aliases, ['Thomas', 'Tom']);
    expect(players.single.otherAliases, ['Tom']);
  });

  test('players omits an empty query and accepts an empty history', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({'players': []}),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    final players = await client.players(query: '   ');

    expect(captured.url.queryParameters.containsKey('q'), isFalse);
    expect(captured.url.queryParameters['limit'], '10');
    expect(players, isEmpty);
  });

  test('player fetches and parses a full profile', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({
            'player': {
              'id': 7,
              'name': 'Thomas',
              'aliases': ['Tom', 'Thomas'],
              'total_plays': 6,
              'wins': 4,
              'win_rate': 0.6667,
              'show_rates': true,
              'first_plays': 2,
              'last_played_at': '2026-10-20',
              'preferred_weight': 'Medium',
              'per_game': [
                {
                  'game_id': 3,
                  'game_name': 'Wingspan',
                  'plays': 4,
                  'wins': 3,
                  'win_rate': 0.75,
                },
              ],
              'head_to_head': [
                {
                  'player_id': 9,
                  'name': 'Sam',
                  'shared_plays': 3,
                  'wins': 2,
                  'opponent_wins': 1,
                },
              ],
              'recent_plays': [
                {
                  'play_id': 'p1',
                  'game_id': 3,
                  'game_name': 'Wingspan',
                  'name': 'Tom',
                  'played_at': '2026-10-20',
                  'won': true,
                },
              ],
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    final profile = await client.player(7);

    expect(captured.method, 'GET');
    expect(captured.url.path, '/api/v1/players/7');
    expect(captured.headers['Authorization'], 'Bearer bg_test');
    expect(profile.id, 7);
    expect(profile.name, 'Thomas');
    expect(profile.aliases, ['Tom', 'Thomas']);
    expect(profile.otherAliases, ['Tom']);
    expect(profile.totalPlays, 6);
    expect(profile.wins, 4);
    expect(profile.winRate, closeTo(0.6667, 0.0001));
    expect(profile.showRates, isTrue);
    expect(profile.firstPlays, 2);
    expect(profile.lastPlayedAt, '2026-10-20');
    expect(profile.preferredWeight, 'Medium');
    expect(profile.perGame.single.gameName, 'Wingspan');
    expect(profile.perGame.single.winRate, 0.75);
    expect(profile.headToHead.single.name, 'Sam');
    expect(profile.headToHead.single.sharedPlays, 3);
    expect(profile.recentPlays.single.playId, 'p1');
    expect(profile.recentPlays.single.name, 'Tom');
    expect(profile.recentPlays.single.won, isTrue);
  });

  test('player maps missing and cross-user ids to an ApiException', () async {
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'error': {'code': 'not_found', 'message': 'Player not found.'},
          }),
          404,
          headers: {'content-type': 'application/json'},
        ),
      ),
    );

    await expectLater(
      client.player(404),
      throwsA(
        isA<ApiException>()
            .having((e) => e.statusCode, 'statusCode', 404)
            .having((e) => e.code, 'code', 'not_found'),
      ),
    );
  });

  test('mergePlayers posts snake_case source and target ids', () async {
    late http.Request captured;
    final client = ApiClient(
      serverUrl: 'https://shelf.example.com',
      token: 'bg_test',
      client: MockClient((request) async {
        captured = request;
        return http.Response(
          jsonEncode({'merged': true, 'source_id': 2, 'target_id': 1}),
          200,
          headers: {'content-type': 'application/json'},
        );
      }),
    );

    await client.mergePlayers(sourceId: 2, targetId: 1);

    expect(captured.method, 'POST');
    expect(captured.url.path, '/api/v1/players/merge');
    expect(jsonDecode(captured.body), {'source_id': 2, 'target_id': 1});
  });
}
