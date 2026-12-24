import 'dart:async';
import 'dart:convert';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/auth/auth_controller.dart';
import 'package:shelf/src/auth/storage.dart';

void main() {
  test('signInWithDemo signs in with the advertised token', () async {
    final requests = <http.Request>[];
    final client = MockClient((request) async {
      requests.add(request);
      if (request.url.path == '/api/v1/auth/config') {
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
      }
      return http.Response(
        jsonEncode({
          'data': {
            'id': 'demo',
            'email': 'demo@theshelf.local',
            'name': 'Shelf Demo',
            'role': 'demo',
          },
        }),
        200,
        headers: {'content-type': 'application/json'},
      );
    });
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithDemo('shelf.example.com', client: client);

    expect(ok, isTrue);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.authenticated);
    expect(state.token, 'bg_demo_token');
    expect(state.profile?.name, 'Shelf Demo');
    expect(storage.savedToken, 'bg_demo_token');
    expect(requests.first.url.path, '/api/v1/auth/config');
    expect(requests.first.headers.containsKey('Authorization'), isFalse);
    expect(requests.last.headers['Authorization'], 'Bearer bg_demo_token');
  });

  test('signInWithDemo reports when the demo is disabled', () async {
    final client = MockClient(
      (_) async => http.Response(
        jsonEncode({
          'data': {
            'demo': {'enabled': false},
          },
        }),
        200,
        headers: {'content-type': 'application/json'},
      ),
    );
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(_FakeAuthStorage())],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithDemo('shelf.example.com', client: client);

    expect(ok, isFalse);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.unauthenticated);
    expect(state.token, isEmpty);
    expect(state.error, contains('not available'));
  });

  test('signInWithSso completes device flow and launches browser', () async {
    final requests = <http.Request>[];
    var polls = 0;
    final launched = <Uri>[];
    final client = MockClient((request) async {
      requests.add(request);
      if (request.url.path == '/api/v1/auth/config') {
        return http.Response(
          jsonEncode({
            'data': {
              'demo': {'enabled': false},
              'sso': {'enabled': true},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/auth/device/start') {
        return http.Response(
          jsonEncode({
            'data': {
              'device_code': 'dev-1',
              'user_code': 'ABCD-EFGH',
              'verification_uri': 'https://shelf.example.com/auth/device',
              'verification_uri_complete':
                  'https://shelf.example.com/auth/device?code=ABCD-EFGH',
              'expires_in': 600,
              'interval': 1,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/auth/device/token') {
        polls++;
        if (polls == 1) {
          return http.Response(
            jsonEncode({
              'error': {'code': 'authorization_pending', 'message': 'Waiting.'},
            }),
            400,
            headers: {'content-type': 'application/json'},
          );
        }
        return http.Response(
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
        );
      }
      if (request.url.path == '/api/v1/me') {
        return http.Response(
          jsonEncode({
            'data': {
              'id': 'u1',
              'email': 'a@b.c',
              'name': 'Alex Doe',
              'role': 'user',
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      return http.Response('{}', 404);
    });
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithSso(
          'shelf.example.com',
          client: client,
          launch: (uri) async {
            launched.add(uri);
            return true;
          },
          pollInterval: const Duration(milliseconds: 1),
        );

    expect(ok, isTrue);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.authenticated);
    expect(state.token, 'bg_sso_token');
    expect(state.profile?.name, 'Alex Doe');
    expect(state.ssoWaiting, isFalse);
    expect(state.ssoUserCode, isEmpty);
    expect(state.ssoVerificationUrl, isEmpty);
    expect(storage.savedToken, 'bg_sso_token');
    expect(
      launched.single.toString(),
      'https://shelf.example.com/auth/device?code=ABCD-EFGH',
    );
    expect(polls, 2);
    final tokenRequest = requests.firstWhere(
      (r) => r.url.path == '/api/v1/auth/device/token',
    );
    expect(tokenRequest.headers.containsKey('Authorization'), isFalse);
  });

  test('signInWithSso reports when SSO is disabled', () async {
    final client = MockClient(
      (_) async => http.Response(
        jsonEncode({
          'data': {
            'demo': {'enabled': false},
            'sso': {'enabled': false},
          },
        }),
        200,
        headers: {'content-type': 'application/json'},
      ),
    );
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithSso('shelf.example.com', client: client);

    expect(ok, isFalse);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.unauthenticated);
    expect(state.ssoWaiting, isFalse);
    expect(state.error, contains("isn't available"));
    expect(storage.savedToken, isNull);
  });

  test('cancelSso stops a pending poll without authenticating', () async {
    final tokenRequestStarted = Completer<void>();
    final releaseToken = Completer<void>();
    final client = MockClient((request) async {
      if (request.url.path == '/api/v1/auth/config') {
        return http.Response(
          jsonEncode({
            'data': {
              'demo': {'enabled': false},
              'sso': {'enabled': true},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/auth/device/start') {
        return http.Response(
          jsonEncode({
            'data': {
              'device_code': 'dev-1',
              'user_code': 'ABCD-EFGH',
              'verification_uri': 'https://shelf.example.com/auth/device',
              'verification_uri_complete':
                  'https://shelf.example.com/auth/device?code=ABCD-EFGH',
              'expires_in': 600,
              'interval': 1,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (!tokenRequestStarted.isCompleted) tokenRequestStarted.complete();
      await releaseToken.future;
      return http.Response(
        jsonEncode({
          'error': {'code': 'authorization_pending', 'message': 'Waiting.'},
        }),
        400,
        headers: {'content-type': 'application/json'},
      );
    });
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final controller = container.read(authControllerProvider.notifier);
    final flow = controller.signInWithSso(
      'shelf.example.com',
      client: client,
      launch: (_) async => true,
      pollInterval: const Duration(milliseconds: 5),
    );
    await tokenRequestStarted.future;
    // Wait for UI state to reflect the pending device flow.
    await Future<void>.delayed(Duration.zero);
    expect(container.read(authControllerProvider).ssoWaiting, isTrue);
    expect(container.read(authControllerProvider).ssoUserCode, 'ABCD-EFGH');

    await controller.cancelSso();
    releaseToken.complete();
    final ok = await flow;

    expect(ok, isFalse);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.unauthenticated);
    expect(state.token, isEmpty);
    expect(state.ssoWaiting, isFalse);
    expect(state.ssoUserCode, isEmpty);
    expect(state.ssoVerificationUrl, isEmpty);
    expect(state.error, isEmpty);
    expect(storage.savedToken, isNull);
  });

  test('signInWithSso surfaces expired_token', () async {
    final client = MockClient((request) async {
      if (request.url.path == '/api/v1/auth/config') {
        return http.Response(
          jsonEncode({
            'data': {
              'demo': {'enabled': false},
              'sso': {'enabled': true},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/auth/device/start') {
        return http.Response(
          jsonEncode({
            'data': {
              'device_code': 'dev-1',
              'user_code': 'ABCD-EFGH',
              'verification_uri': 'https://shelf.example.com/auth/device',
              'verification_uri_complete':
                  'https://shelf.example.com/auth/device?code=ABCD-EFGH',
              'expires_in': 600,
              'interval': 1,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      return http.Response(
        jsonEncode({
          'error': {'code': 'expired_token', 'message': 'Expired.'},
        }),
        400,
        headers: {'content-type': 'application/json'},
      );
    });
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithSso(
          'shelf.example.com',
          client: client,
          launch: (_) async => true,
          pollInterval: const Duration(milliseconds: 1),
        );

    expect(ok, isFalse);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.unauthenticated);
    expect(state.ssoWaiting, isFalse);
    expect(state.ssoUserCode, isEmpty);
    expect(state.ssoVerificationUrl, isEmpty);
    expect(state.error, contains('expired'));
  });
  test('signInWithSso stops on access_denied', () async {
    final client = MockClient((request) async {
      if (request.url.path == '/api/v1/auth/config') {
        return http.Response(
          jsonEncode({
            'data': {
              'demo': {'enabled': false},
              'sso': {'enabled': true},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      if (request.url.path == '/api/v1/auth/device/start') {
        return http.Response(
          jsonEncode({
            'data': {
              'device_code': 'dev-1',
              'user_code': 'K7M4QX',
              'verification_uri': 'https://shelf.example.com/auth/device',
              'verification_uri_complete':
                  'https://shelf.example.com/auth/device?code=K7M4QX',
              'expires_in': 600,
              'interval': 1,
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        );
      }
      return http.Response(
        jsonEncode({
          'error': {'code': 'access_denied', 'message': 'Denied.'},
        }),
        400,
        headers: {'content-type': 'application/json'},
      );
    });
    final storage = _FakeAuthStorage();
    final container = ProviderContainer(
      overrides: [authStorageProvider.overrideWithValue(storage)],
    );
    addTearDown(container.dispose);
    container.read(authControllerProvider);
    await Future<void>.delayed(Duration.zero);

    final ok = await container
        .read(authControllerProvider.notifier)
        .signInWithSso(
          'shelf.example.com',
          client: client,
          launch: (_) async => true,
          pollInterval: const Duration(milliseconds: 1),
        );

    expect(ok, isFalse);
    final state = container.read(authControllerProvider);
    expect(state.status, AuthStatus.unauthenticated);
    expect(state.ssoWaiting, isFalse);
    expect(state.ssoUserCode, isEmpty);
    expect(state.error, contains('cancelled'));
    expect(storage.savedToken, isNull);
  });
}

class _FakeAuthStorage extends AuthStorage {
  String? savedToken;

  @override
  Future<String?> readServer() async => null;

  @override
  Future<String?> readToken() async => null;

  @override
  Future<String> readTheme() async => 'system';

  @override
  Future<void> save(String serverUrl, String token) async {
    savedToken = token;
  }
}
