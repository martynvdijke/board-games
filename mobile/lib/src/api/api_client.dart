import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import '../telemetry/telemetry.dart';
import 'api_exception.dart';
import 'models.dart';
import '../notifications/push_config.dart';

class GamesPage {
  const GamesPage({
    required this.items,
    required this.total,
    required this.hasMore,
  });
  final List<Game> items;
  final int total;
  final bool hasMore;
}

class PlaysPage {
  const PlaysPage({
    required this.items,
    required this.total,
    required this.hasMore,
  });
  final List<Play> items;
  final int total;
  final bool hasMore;
}

/// Thin, testable wrapper around the public `/api/v1` contract.
class ApiClient {
  ApiClient({
    required String serverUrl,
    required this.token,
    http.Client? client,
    this.onUnauthorized,
  }) : baseUrl = normalizeServerUrl(serverUrl),
       _client = client ?? http.Client();

  final String baseUrl;
  final String token;
  final http.Client _client;

  /// Fired once per 401 response so a revoked token signs the session out from
  /// anywhere in the app instead of surfacing an error per screen.
  final void Function()? onUnauthorized;

  static String normalizeServerUrl(String raw) {
    var value = raw.trim();
    while (value.endsWith('/')) {
      value = value.substring(0, value.length - 1);
    }
    if (value.isEmpty) return value;
    if (!value.startsWith('http://') && !value.startsWith('https://')) {
      value = 'https://$value';
    }
    if (value.endsWith('/api/v1')) value = value.substring(0, value.length - 7);
    return value;
  }

  Uri _uri(String path, [Map<String, String>? query]) {
    final uri = Uri.parse('$baseUrl/api/v1$path');
    if (query == null || query.isEmpty) return uri;
    return uri.replace(queryParameters: {...uri.queryParameters, ...query});
  }

  /// Loads the public auth configuration. This endpoint is intentionally
  /// unauthenticated, so no stored token is ever sent with the request.
  static Future<AuthConfig> fetchAuthConfig(
    String rawServerUrl, {
    http.Client? client,
  }) async {
    final baseUrl = normalizeServerUrl(rawServerUrl);
    if (baseUrl.isEmpty) {
      throw const ApiException('Enter your shelf address to load the demo.');
    }
    final span = Telemetry.instance.beginSpan(
      'HTTP GET /auth/config',
      attributes: {
        'http.request.method': 'GET',
        'url.path': '/api/v1/auth/config',
        'shelf.api': true,
      },
      kind: 3,
    );
    final httpClient = client ?? http.Client();
    try {
      final request =
          http.Request('GET', Uri.parse('$baseUrl/api/v1/auth/config'))
            ..headers.addAll({
              'Accept': 'application/json',
              'traceparent': span.traceparent,
            });
      final streamed = await httpClient
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = asMap(decoded['error']);
        throw ApiException(
          stringOf(error, 'message', 'Could not load the demo account.'),
          statusCode: response.statusCode,
          code: stringOf(error, 'code', 'request_failed'),
        );
      }
      span.end(httpStatus: response.statusCode);
      return AuthConfig.fromJson(asMap(decoded['data']));
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
        'Could not reach the server. Check the URL and your connection.',
      );
    } finally {
      if (client == null) httpClient.close();
    }
  }

  /// Starts the browser-based device sign-in flow. Public endpoint: no
  /// Authorization header is sent.
  static Future<DeviceAuthStart> startDeviceAuth(
    String rawServerUrl, {
    String deviceName = 'The Shelf Android',
    http.Client? client,
  }) async {
    final baseUrl = normalizeServerUrl(rawServerUrl);
    if (baseUrl.isEmpty) {
      throw const ApiException('Enter your shelf address to sign in.');
    }
    final span = Telemetry.instance.beginSpan(
      'HTTP POST /auth/device/start',
      attributes: {
        'http.request.method': 'POST',
        'url.path': '/api/v1/auth/device/start',
        'shelf.api': true,
      },
      kind: 3,
    );
    final httpClient = client ?? http.Client();
    try {
      final request =
          http.Request('POST', Uri.parse('$baseUrl/api/v1/auth/device/start'))
            ..headers.addAll({
              'Accept': 'application/json',
              'Content-Type': 'application/json',
              'traceparent': span.traceparent,
            })
            ..body = jsonEncode({'device_name': deviceName});
      final streamed = await httpClient
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = asMap(decoded['error']);
        throw ApiException(
          stringOf(error, 'message', 'Could not start SSO sign-in. Try again.'),
          statusCode: response.statusCode,
          code: stringOf(error, 'code', 'request_failed'),
        );
      }
      span.end(httpStatus: response.statusCode);
      return DeviceAuthStart.fromJson(asMap(decoded['data']));
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
        'Could not reach the server. Check the URL and your connection.',
      );
    } finally {
      if (client == null) httpClient.close();
    }
  }

  /// Polls the device sign-in endpoint once. Pending/expired/invalid states
  /// come back as [ApiException] with the server's error code intact.
  static Future<String> pollDeviceAuth(
    String rawServerUrl,
    String deviceCode, {
    http.Client? client,
  }) async {
    final baseUrl = normalizeServerUrl(rawServerUrl);
    if (baseUrl.isEmpty) {
      throw const ApiException('Enter your shelf address to sign in.');
    }
    final span = Telemetry.instance.beginSpan(
      'HTTP POST /auth/device/token',
      attributes: {
        'http.request.method': 'POST',
        'url.path': '/api/v1/auth/device/token',
        'shelf.api': true,
      },
      kind: 3,
    );
    final httpClient = client ?? http.Client();
    try {
      final request =
          http.Request('POST', Uri.parse('$baseUrl/api/v1/auth/device/token'))
            ..headers.addAll({
              'Accept': 'application/json',
              'Content-Type': 'application/json',
              'traceparent': span.traceparent,
            })
            ..body = jsonEncode({'device_code': deviceCode});
      final streamed = await httpClient
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = asMap(decoded['error']);
        throw ApiException(
          stringOf(error, 'message', 'Sign-in is still pending.'),
          statusCode: response.statusCode,
          code: stringOf(error, 'code', 'request_failed'),
        );
      }
      final data = asMap(decoded['data']);
      final token = stringOf(data, 'token');
      if (token.isEmpty) {
        throw const ApiException('The server returned no sign-in token.');
      }
      span.end(httpStatus: response.statusCode);
      return token;
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
        'Could not reach the server. Check the URL and your connection.',
      );
    } finally {
      if (client == null) httpClient.close();
    }
  }

  /// Loads the server's Firebase client configuration. The values are served at
  /// runtime, so the app build carries no google-services.json.
  Future<PushConfig> pushConfig() async {
    final data = await _send('GET', '/push/config', route: '/push/config');
    return PushConfig.fromJson(asMap(data['data']));
  }

  /// Registers (or refreshes) this device's FCM token with the server.
  Future<void> registerDevice({
    required String token,
    required String platform,
    required String deviceName,
    required String appVersion,
  }) async {
    await _send(
      'POST',
      '/push/devices',
      body: {
        'token': token,
        'platform': platform,
        'device_name': deviceName,
        'app_version': appVersion,
      },
      route: '/push/devices',
    );
  }

  /// Removes this device's token, so it stops receiving notifications.
  Future<void> unregisterDevice(String token) async {
    await _send(
      'DELETE',
      '/push/devices',
      body: {'token': token},
      route: '/push/devices',
    );
  }

  Future<UserProfile> me() async {
    final data = await _send('GET', '/me', route: '/me');
    return UserProfile.fromJson(asMap(data['data']));
  }

  Future<GamesPage> games({
    String query = '',
    String status = '',
    String sort = 'name',
    int limit = 48,
    int offset = 0,
    int players = 0,
    int maxPlaytime = 0,
    double minWeight = 0,
    double maxWeight = 0,
    String category = '',
    String mechanic = '',
  }) async {
    final params = <String, String>{
      'limit': '$limit',
      'offset': '$offset',
      'sort': sort,
      if (query.trim().isNotEmpty) 'q': query.trim(),
      if (status.isNotEmpty) 'status': status,
      if (players > 0) 'players': '$players',
      if (maxPlaytime > 0) 'max_playtime': '$maxPlaytime',
      if (minWeight > 0) 'min_weight': minWeight.toStringAsFixed(1),
      if (maxWeight > 0) 'max_weight': maxWeight.toStringAsFixed(1),
      if (category.trim().isNotEmpty) 'category': category.trim(),
      if (mechanic.trim().isNotEmpty) 'mechanic': mechanic.trim(),
    };
    final data = await _send('GET', '/games', query: params, route: '/games');
    final pagination = asMap(data['pagination']);
    return GamesPage(
      items: asList(data['data']).map(Game.fromJson).toList(),
      total: intOf(pagination, 'total'),
      hasMore: boolOf(pagination, 'has_more'),
    );
  }

  Future<GameDetail> game(int id) async {
    final data = await _send('GET', '/games/$id', route: '/games/{id}');
    return GameDetail.fromJson(asMap(data['data']));
  }

  Future<GameDetail> patchGame(int id, Map<String, Object?> patch) async {
    final data = await _send(
      'PATCH',
      '/games/$id',
      body: patch,
      route: '/games/{id}',
    );
    return GameDetail.fromJson(asMap(data['data']));
  }

  Future<PlaysPage> plays({
    int? gameId,
    int? year,
    int limit = 50,
    int offset = 0,
  }) async {
    final params = <String, String>{
      'limit': '$limit',
      'offset': '$offset',
      if (gameId != null) 'game_id': '$gameId',
      if (year != null && year > 0) 'year': '$year',
    };
    final data = await _send('GET', '/plays', query: params, route: '/plays');
    final pagination = asMap(data['pagination']);
    return PlaysPage(
      items: asList(data['data']).map(Play.fromJson).toList(),
      total: intOf(pagination, 'total'),
      hasMore: boolOf(pagination, 'has_more'),
    );
  }

  Future<Play> createPlay(PlayInput input) async {
    final data = await _send(
      'POST',
      '/plays',
      body: input.toJson(),
      route: '/plays',
    );
    return Play.fromJson(asMap(data['data']));
  }

  Future<Play> updatePlay(int id, PlayInput input) async {
    final data = await _send(
      'PATCH',
      '/plays/$id',
      body: input.toJson(),
      route: '/plays/{id}',
    );
    return Play.fromJson(asMap(data['data']));
  }

  Future<void> deletePlay(int id) async {
    await _send('DELETE', '/plays/$id', route: '/plays/{id}');
  }

  Future<void> deleteAccount() async {
    await _send('DELETE', '/me', route: '/me');
  }

  /// Downloads the signed-in account export as raw JSON bytes. The endpoint
  /// answers with a bare JSON document rather than the usual `data` envelope.
  Future<Uint8List> exportAccount() async {
    final span = Telemetry.instance.beginSpan(
      'HTTP GET /me/export',
      attributes: {
        'http.request.method': 'GET',
        'url.path': '/api/v1/me/export',
        'shelf.api': true,
      },
      kind: 3,
    );
    try {
      final request = http.Request('GET', _uri('/me/export'))
        ..headers.addAll({
          'Authorization': 'Bearer $token',
          'Accept': 'application/json',
          'traceparent': span.traceparent,
        });
      final streamed = await _client
          .send(request)
          .timeout(const Duration(seconds: 60));
      final response = await http.Response.fromStream(streamed);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = asMap(_decode(response.body)['error']);
        if (response.statusCode == 401) onUnauthorized?.call();
        throw ApiException(
          stringOf(
            error,
            'message',
            response.statusCode == 401
                ? 'That sign-in is no longer valid. Sign in again.'
                : 'The export could not be downloaded.',
          ),
          statusCode: response.statusCode,
          code: stringOf(error, 'code', 'request_failed'),
        );
      }
      span.end(httpStatus: response.statusCode);
      return response.bodyBytes;
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
        'Could not reach the server. Check your connection and try again.',
      );
    }
  }

  Future<Stats> stats({int? year}) async {
    final data = await _send(
      'GET',
      '/stats',
      query: {if (year != null && year > 0) 'year': '$year'},
      route: '/stats',
    );
    return Stats.fromJson(asMap(data['data']));
  }

  Future<SyncRun?> sync() async {
    final data = await _send('GET', '/sync', route: '/sync');
    final value = data['data'];
    if (value is! Map) return null;
    return SyncRun.fromJson(asMap(value));
  }

  Future<SyncRun?> startSync() async {
    final data = await _send('POST', '/sync', route: '/sync');
    final value = data['data'];
    if (value is! Map) return null;
    return SyncRun.fromJson(asMap(value));
  }

  Future<Map<String, dynamic>> _send(
    String method,
    String path, {
    Map<String, String>? query,
    Map<String, Object?>? body,
    required String route,
  }) async {
    final span = Telemetry.instance.beginSpan(
      'HTTP $method $route',
      attributes: {
        'http.request.method': method,
        'url.path': '/api/v1$route',
        'shelf.api': true,
      },
      kind: 3,
    );
    final headers = <String, String>{
      'Authorization': 'Bearer $token',
      'Accept': 'application/json',
      'traceparent': span.traceparent,
      if (body != null) 'Content-Type': 'application/json',
    };
    try {
      final request = http.Request(method, _uri(path, query))
        ..headers.addAll(headers);
      if (body != null) request.body = jsonEncode(body);
      final streamed = await _client
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = asMap(decoded['error']);
        final fields = <String, String>{};
        for (final entry in asMap(error['fields']).entries) {
          fields[entry.key] = entry.value.toString();
        }
        if (response.statusCode == 401) onUnauthorized?.call();
        throw ApiException(
          stringOf(error, 'message', 'That request could not be completed.'),
          statusCode: response.statusCode,
          code: stringOf(error, 'code', 'request_failed'),
          fields: fields,
        );
      }
      span.end(httpStatus: response.statusCode);
      return decoded;
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      if (error is http.ClientException) {
        throw ApiException(
          'Could not reach the server. Check the URL and your connection.',
        );
      }
      throw ApiException(
        'Could not reach the server. Check the URL and your connection.',
      );
    }
  }

  static Map<String, dynamic> _decode(String body) {
    if (body.trim().isEmpty) return const {};
    try {
      final decoded = jsonDecode(body);
      return decoded is Map ? lowerKeys(decoded) : const {};
    } on FormatException {
      return const {};
    }
  }

  void close() => _client.close();
}
