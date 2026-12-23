import 'dart:async';
import 'dart:convert';

import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:shelf/src/api/api_client.dart';
import 'package:shelf/src/notifications/push_config.dart';
import 'package:shelf/src/notifications/push_service.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test(
    'never chosen auto-enables and registers the token after permission',
    () async {
      SharedPreferences.setMockInitialValues({});
      final events = <String>[];
      final requests = <http.Request>[];
      final backend = _FakePushBackend(events: events);
      addTearDown(backend.dispose);
      final service = _service(backend, events, requests);

      final enabled = await service.ensureEnabled();

      expect(enabled, isTrue);
      expect(events, [
        'GET /api/v1/push/config',
        'initialize',
        'permission',
        'token',
        'POST /api/v1/push/devices',
      ]);
      final registration = requests.last;
      expect(registration.method, 'POST');
      expect(jsonDecode(registration.body)['token'], 'fresh-fcm-token');
      final prefs = await SharedPreferences.getInstance();
      expect(prefs.getBool(notificationsEnabledKey), isTrue);
    },
  );

  test('explicit opt-out stays off without prompting or registering', () async {
    SharedPreferences.setMockInitialValues({notificationsEnabledKey: false});
    final events = <String>[];
    final requests = <http.Request>[];
    final backend = _FakePushBackend(events: events);
    addTearDown(backend.dispose);
    final service = _service(backend, events, requests);

    final enabled = await service.ensureEnabled();

    expect(enabled, isFalse);
    expect(events, isEmpty);
    expect(requests, isEmpty);
    expect(backend.isInitialized, isFalse);
    final prefs = await SharedPreferences.getInstance();
    expect(prefs.getBool(notificationsEnabledKey), isFalse);
  });

  test('stored choice true restores Firebase without asking again', () async {
    SharedPreferences.setMockInitialValues({notificationsEnabledKey: true});
    final events = <String>[];
    final requests = <http.Request>[];
    final backend = _FakePushBackend(events: events);
    addTearDown(backend.dispose);
    final service = _service(backend, events, requests);

    final enabled = await service.ensureEnabled();
    await pumpEventQueue();

    expect(enabled, isTrue);
    expect(events, [
      'GET /api/v1/push/config',
      'initialize',
      'token',
      'POST /api/v1/push/devices',
    ]);
    expect(events, isNot(contains('permission')));
    expect(backend.isInitialized, isTrue);
    final prefs = await SharedPreferences.getInstance();
    expect(prefs.getBool(notificationsEnabledKey), isTrue);
  });

  test('denied permission persists opt-out and registers nothing', () async {
    SharedPreferences.setMockInitialValues({});
    final events = <String>[];
    final requests = <http.Request>[];
    final backend = _FakePushBackend(
      events: events,
      permission: AuthorizationStatus.denied,
    );
    addTearDown(backend.dispose);
    final service = _service(backend, events, requests);

    expect(await service.ensureEnabled(), isFalse);
    expect(events, ['GET /api/v1/push/config', 'initialize', 'permission']);
    final prefs = await SharedPreferences.getInstance();
    expect(prefs.getBool(notificationsEnabledKey), isFalse);

    expect(await service.ensureEnabled(), isFalse);
    expect(events, ['GET /api/v1/push/config', 'initialize', 'permission']);
    expect(requests.where((r) => r.method == 'POST'), isEmpty);
  });

  test('disable unregisters and records the explicit opt-out', () async {
    SharedPreferences.setMockInitialValues({notificationsEnabledKey: true});
    final events = <String>[];
    final requests = <http.Request>[];
    final backend = _FakePushBackend(
      events: events,
      initialized: true,
      token: 'old-token',
    );
    addTearDown(backend.dispose);
    final service = _service(backend, events, requests);

    await service.disable();

    expect(events, ['token', 'DELETE /api/v1/push/devices', 'delete-token']);
    expect(jsonDecode(requests.single.body)['token'], 'old-token');
    final prefs = await SharedPreferences.getInstance();
    expect(prefs.getBool(notificationsEnabledKey), isFalse);
  });
}

PushService _service(
  _FakePushBackend backend,
  List<String> events,
  List<http.Request> requests,
) {
  final api = ApiClient(
    serverUrl: 'https://shelf.example.com',
    token: 'bg_test',
    client: MockClient((request) async {
      requests.add(request);
      events.add('${request.method} ${request.url.path}');
      if (request.url.path == '/api/v1/push/config') {
        return http.Response(
          jsonEncode({
            'data': {
              'enabled': true,
              'firebase': {
                'api_key': 'test-key',
                'app_id': '1:1:android:test',
                'messaging_sender_id': '1',
                'project_id': 'test-project',
              },
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/push/devices') {
        return http.Response(
          jsonEncode({
            'data': {'ok': true},
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      return http.Response(
        jsonEncode({
          'error': {'code': 'not_found', 'message': 'Not found.'},
        }),
        404,
        headers: {'content-type': 'application/json'},
      );
    }),
  );
  return PushService(api, backend: backend);
}

class _FakePushBackend implements PushBackend {
  _FakePushBackend({
    required this.events,
    this.initialized = false,
    this.permission = AuthorizationStatus.authorized,
    this.token = 'fresh-fcm-token',
  });

  final List<String> events;
  bool initialized;
  AuthorizationStatus permission;
  String? token;

  final _messages = StreamController<RemoteMessage>.broadcast();
  final _opened = StreamController<RemoteMessage>.broadcast();
  final _refreshes = StreamController<String>.broadcast();

  @override
  bool get isInitialized => initialized;

  @override
  Future<void> initialize(PushConfig config) async {
    events.add('initialize');
    initialized = true;
  }

  @override
  Future<AuthorizationStatus> requestPermission() async {
    events.add('permission');
    return permission;
  }

  @override
  Future<String?> getToken() async {
    events.add('token');
    return token;
  }

  @override
  Future<void> deleteToken() async {
    events.add('delete-token');
    token = null;
  }

  @override
  Future<RemoteMessage?> getInitialMessage() async => null;

  @override
  Stream<RemoteMessage> get onMessage => _messages.stream;

  @override
  Stream<RemoteMessage> get onMessageOpenedApp => _opened.stream;

  @override
  Stream<String> get onTokenRefresh => _refreshes.stream;

  Future<void> dispose() async {
    await _messages.close();
    await _opened.close();
    await _refreshes.close();
  }
}
