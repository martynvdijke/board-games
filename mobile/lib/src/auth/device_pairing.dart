import 'dart:convert';

import 'package:http/http.dart' as http;

import '../api/api_client.dart';
import '../api/api_exception.dart';
import '../api/models.dart';
import '../telemetry/telemetry.dart';

/// Formats a pairing code for display. The wire format carries no dash; the UI
/// groups the six characters (K7M-4QX) so they are easy to read and compare.
String formatPairingCode(String code) {
  final cleaned = code.toUpperCase().replaceAll(RegExp(r'[\s_-]'), '');
  if (cleaned.length == 6) {
    return '${cleaned.substring(0, 3)}-${cleaned.substring(3)}';
  }
  if (cleaned.length == 8) {
    return '${cleaned.substring(0, 4)}-${cleaned.substring(4)}';
  }
  return code;
}

/// Base verification page for an already-signed-in browser to enter the code.
String pairingVerificationUri(String verificationUriComplete) {
  final index = verificationUriComplete.indexOf('?');
  return index < 0
      ? verificationUriComplete
      : verificationUriComplete.substring(0, index);
}

sealed class DevicePairingResult {
  const DevicePairingResult();
}

class PairingApproved extends DevicePairingResult {
  const PairingApproved({
    required this.token,
    required this.tokenType,
    required this.expiresIn,
    required this.user,
  });

  final String token;
  final String tokenType;
  final int expiresIn;
  final Map<String, dynamic> user;
}

class PairingPending extends DevicePairingResult {
  const PairingPending(this.message);
  final String message;
}

class PairingSlowDown extends DevicePairingResult {
  const PairingSlowDown(this.message);
  final String message;
}

class PairingAccessDenied extends DevicePairingResult {
  const PairingAccessDenied(this.message);
  final String message;
}

class PairingExpired extends DevicePairingResult {
  const PairingExpired(this.message);
  final String message;
}

class PairingInvalidGrant extends DevicePairingResult {
  const PairingInvalidGrant(this.message);
  final String message;
}

/// Client for the public device-pairing protocol. It uses the existing
/// `/api/v1/auth/device/start` and `/api/v1/auth/device/token` endpoints and
/// tolerates both the enveloped API responses and the flat spec responses.
class DevicePairingClient {
  DevicePairingClient({required String serverUrl, http.Client? client})
    : baseUrl = ApiClient.normalizeServerUrl(serverUrl),
      _client = client ?? http.Client(),
      _ownsClient = client == null;

  final String baseUrl;
  final http.Client _client;
  final bool _ownsClient;

  static String? _errorCode(Map<String, dynamic> decoded) {
    final error = decoded['error'];
    if (error is String) return error.toLowerCase();
    if (error is Map) {
      final code = error['code'] ?? error['error'];
      if (code != null) return code.toString().toLowerCase();
    }
    return null;
  }

  static String _errorMessage(Map<String, dynamic> decoded, String fallback) {
    final error = decoded['error'];
    if (error is Map) {
      final message = error['message'] ?? error['error_description'];
      if (message != null && message.toString().isNotEmpty) {
        return message.toString();
      }
    }
    final description = decoded['error_description'];
    if (description != null && description.toString().isNotEmpty) {
      return description.toString();
    }
    return fallback;
  }

  static Map<String, dynamic> _payload(Map<String, dynamic> decoded) {
    final data = decoded['data'];
    if (data is Map) return lowerKeys(data);
    return decoded;
  }

  Future<DeviceAuthStart> start({
    String deviceName = 'The Shelf Android',
  }) async {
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
    try {
      final request =
          http.Request('POST', Uri.parse('$baseUrl/api/v1/auth/device/start'))
            ..headers.addAll({
              'Accept': 'application/json',
              'Content-Type': 'application/json',
              'traceparent': span.traceparent,
            })
            ..body = jsonEncode({'device_name': deviceName});
      final streamed = await _client
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode < 200 || response.statusCode >= 300) {
        final error = decoded['error'];
        final message = _errorMessage(
          decoded,
          error is Map
              ? 'Could not start sign-in. Try again.'
              : 'Could not start SSO sign-in. Try again.',
        );
        throw ApiException(
          message,
          statusCode: response.statusCode,
          code: _errorCode(decoded) ?? 'request_failed',
        );
      }
      span.end(httpStatus: response.statusCode);
      return DeviceAuthStart.fromJson(_payload(decoded));
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
        'Could not reach the server. Check the URL and your connection.',
      );
    }
  }

  Future<DevicePairingResult> poll(String deviceCode) async {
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
    try {
      final request =
          http.Request('POST', Uri.parse('$baseUrl/api/v1/auth/device/token'))
            ..headers.addAll({
              'Accept': 'application/json',
              'Content-Type': 'application/json',
              'traceparent': span.traceparent,
            })
            ..body = jsonEncode({'device_code': deviceCode});
      final streamed = await _client
          .send(request)
          .timeout(const Duration(seconds: 25));
      final response = await http.Response.fromStream(streamed);
      final decoded = _decode(response.body);
      if (response.statusCode >= 200 && response.statusCode < 300) {
        final data = _payload(decoded);
        final token = stringOf(data, 'token');
        if (token.isEmpty) {
          throw const ApiException('The server returned no sign-in token.');
        }
        span.end(httpStatus: response.statusCode);
        return PairingApproved(
          token: token,
          tokenType: stringOf(data, 'token_type', 'Bearer'),
          expiresIn: intOf(data, 'expires_in'),
          user: asMap(data['user']),
        );
      }
      final code = _errorCode(decoded) ?? 'request_failed';
      final message = _errorMessage(decoded, 'Sign-in is still pending.');
      span.end(httpStatus: response.statusCode);
      switch (code) {
        case 'authorization_pending':
          return PairingPending(message);
        case 'slow_down':
          return PairingSlowDown(message);
        case 'access_denied':
          return PairingAccessDenied(message);
        case 'expired_token':
          return PairingExpired(message);
        case 'invalid_grant':
          return PairingInvalidGrant(message);
        default:
          throw ApiException(
            message,
            statusCode: response.statusCode,
            code: code,
          );
      }
    } on ApiException catch (error) {
      span.end(httpStatus: error.statusCode, failure: error);
      rethrow;
    } catch (error) {
      span.end(failure: error);
      throw const ApiException(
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

  void close() {
    if (_ownsClient) _client.close();
  }
}
