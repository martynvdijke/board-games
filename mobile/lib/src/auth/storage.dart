import 'dart:convert';

import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// The credentials restored at launch.
class AuthCredentials {
  const AuthCredentials({required this.serverUrl, required this.token});

  final String serverUrl;
  final String token;
}

class AuthStorage {
  AuthStorage({FlutterSecureStorage? secure})
    : _secure = secure ?? const FlutterSecureStorage();

  /// A single key holding `{ "server": ..., "token": ... }`. Writing one value
  /// keeps the pair atomic: an interrupted write can never leave a server
  /// without its token.
  static const _authKey = 'shelf.auth';

  /// Legacy keys, only read once to migrate existing installs.
  static const _serverKey = 'shelf.server';
  static const _tokenKey = 'shelf.token';

  static const _themeKey = 'shelf.theme';

  final FlutterSecureStorage _secure;

  Future<String?> readServer() async => (await _read())?.serverUrl;
  Future<String?> readToken() async => (await _read())?.token;

  Future<void> save(String serverUrl, String token) async {
    await _secure.write(
      key: _authKey,
      value: jsonEncode({'server': serverUrl, 'token': token}),
    );
    // The legacy pair is redundant now; drop it so a stale half can never be
    // preferred again. A failed cleanup is harmless.
    await _deleteLegacy();
  }

  Future<void> clear() async {
    try {
      await _secure.delete(key: _authKey);
    } catch (_) {
      // Signing out must succeed even if the keystore is unhappy.
    }
    await _deleteLegacy();
  }

  Future<String> readTheme() async {
    final prefs = await SharedPreferences.getInstance();
    return prefs.getString(_themeKey) ?? 'system';
  }

  Future<void> writeTheme(String value) async {
    final prefs = await SharedPreferences.getInstance();
    await prefs.setString(_themeKey, value);
  }

  /// Reads the combined record, migrating the two legacy keys on first use.
  Future<AuthCredentials?> _read() async {
    final raw = await _secure.read(key: _authKey);
    if (raw != null && raw.isNotEmpty) {
      final decoded = _decode(raw);
      if (decoded != null) return decoded;
    }
    final server = await _secure.read(key: _serverKey);
    final token = await _secure.read(key: _tokenKey);
    if (server == null || server.isEmpty || token == null || token.isEmpty) {
      return null;
    }
    final credentials = AuthCredentials(serverUrl: server, token: token);
    try {
      await save(server, token);
    } catch (_) {
      // Migration is best effort; the legacy values still work this launch.
    }
    return credentials;
  }

  AuthCredentials? _decode(String raw) {
    try {
      final value = jsonDecode(raw);
      if (value is! Map) return null;
      final server = value['server'];
      final token = value['token'];
      if (server is! String || token is! String) return null;
      if (server.isEmpty || token.isEmpty) return null;
      return AuthCredentials(serverUrl: server, token: token);
    } on FormatException {
      return null;
    }
  }

  Future<void> _deleteLegacy() async {
    for (final key in const [_serverKey, _tokenKey]) {
      try {
        await _secure.delete(key: key);
      } catch (_) {
        // Best effort: the combined key is authoritative.
      }
    }
  }
}
