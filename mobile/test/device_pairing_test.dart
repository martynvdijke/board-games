import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:shelf/src/auth/device_pairing.dart';

void main() {
  test('formatPairingCode groups six characters for display', () {
    expect(formatPairingCode('K7M4QX'), 'K7M-4QX');
    expect(formatPairingCode('k7m 4qx'), 'K7M-4QX');
    expect(formatPairingCode('k7m_4qx'), 'K7M-4QX');
    expect(formatPairingCode('ABCD-EFGH'), 'ABCD-EFGH');
    expect(
      pairingVerificationUri('https://shelf.example/auth/device?code=K7M4QX'),
      'https://shelf.example/auth/device',
    );
  });

  test(
    'start tolerates the flat spec payload and omits Authorization',
    () async {
      late http.Request captured;
      final client = DevicePairingClient(
        serverUrl: 'shelf.example',
        client: MockClient((request) async {
          captured = request;
          return http.Response(
            jsonEncode({
              'device_code': 'dev-1',
              'user_code': 'K7M4QX',
              'verification_uri': 'https://shelf.example/auth/device',
              'verification_uri_complete':
                  'https://shelf.example/auth/device?code=K7M4QX',
              'expires_in': 600,
              'interval': 2,
            }),
            200,
            headers: {'content-type': 'application/json'},
          );
        }),
      );
      final start = await client.start(deviceName: 'TV');
      client.close();
      expect(captured.url.path, '/api/v1/auth/device/start');
      expect(captured.headers.containsKey('Authorization'), isFalse);
      expect(jsonDecode(captured.body), {'device_name': 'TV'});
      expect(start.userCode, 'K7M4QX');
      expect(start.interval, 2);
    },
  );

  test('poll maps protocol errors to typed results', () async {
    Future<DevicePairingResult> pollWith(Map<String, Object?> body) async {
      final client = DevicePairingClient(
        serverUrl: 'https://shelf.example',
        client: MockClient(
          (_) async => http.Response(
            jsonEncode(body),
            400,
            headers: {'content-type': 'application/json'},
          ),
        ),
      );
      try {
        return await client.poll('dev-1');
      } finally {
        client.close();
      }
    }

    expect(
      await pollWith({'error': 'authorization_pending'}),
      isA<PairingPending>(),
    );
    expect(await pollWith({'error': 'slow_down'}), isA<PairingSlowDown>());
    expect(
      await pollWith({'error': 'access_denied'}),
      isA<PairingAccessDenied>(),
    );
    expect(await pollWith({'error': 'expired_token'}), isA<PairingExpired>());
    expect(
      await pollWith({'error': 'invalid_grant'}),
      isA<PairingInvalidGrant>(),
    );
    expect(
      await pollWith({
        'error': {'code': 'authorization_pending', 'message': 'Waiting.'},
      }),
      isA<PairingPending>().having((r) => r.message, 'message', 'Waiting.'),
    );
  });

  test('poll returns an approved token with user details', () async {
    final client = DevicePairingClient(
      serverUrl: 'https://shelf.example',
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'data': {
              'token': 'sess_123',
              'token_type': 'Bearer',
              'expires_in': 7776000,
              'user': {'id': 'u1', 'name': 'Alex'},
            },
          }),
          200,
          headers: {'content-type': 'application/json'},
        ),
      ),
    );
    final result = await client.poll('dev-1');
    client.close();
    expect(result, isA<PairingApproved>());
    final approved = result as PairingApproved;
    expect(approved.token, 'sess_123');
    expect(approved.user['id'], 'u1');
  });
}
