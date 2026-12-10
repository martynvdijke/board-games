import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:http/http.dart' as http;

import '../api/api_client.dart';
import '../api/api_exception.dart';
import '../api/models.dart';
import '../config.dart';
import 'storage.dart';

enum AuthStatus { loading, unauthenticated, authenticated }

class AuthState {
  const AuthState({
    required this.status,
    this.profile,
    this.serverUrl = defaultServerUrl,
    this.token = '',
    this.error = '',
    this.offline = false,
  });

  final AuthStatus status;
  final UserProfile? profile;
  final String serverUrl;
  final String token;
  final String error;

  /// True when the stored token could not be validated yet because the server
  /// was unreachable. The session stays signed in and is revalidated in the
  /// background.
  final bool offline;

  AuthState copyWith({
    AuthStatus? status,
    UserProfile? profile,
    String? serverUrl,
    String? token,
    String? error,
    bool? offline,
  }) {
    return AuthState(
      status: status ?? this.status,
      profile: profile ?? this.profile,
      serverUrl: serverUrl ?? this.serverUrl,
      token: token ?? this.token,
      error: error ?? this.error,
      offline: offline ?? this.offline,
    );
  }
}

final authStorageProvider = Provider<AuthStorage>((ref) => AuthStorage());

final authControllerProvider = NotifierProvider<AuthController, AuthState>(
  AuthController.new,
);

class AuthController extends Notifier<AuthState> {
  Timer? _revalidateTimer;
  bool _revalidating = false;
  bool _expiring = false;

  @override
  AuthState build() {
    ref.onDispose(() => _revalidateTimer?.cancel());
    scheduleMicrotask(_restore);
    return const AuthState(status: AuthStatus.loading);
  }

  AuthStorage get _storage => ref.read(authStorageProvider);

  /// A token is only ever discarded when the server actively rejects it.
  /// Transport failures (offline, timeout, 5xx) leave the session intact.
  static bool _rejected(ApiException error) =>
      error.statusCode == 401 || error.statusCode == 403;

  Future<void> _restore() async {
    final server = await _storage.readServer();
    final token = await _storage.readToken();
    if (server == null || server.isEmpty || token == null || token.isEmpty) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: resolveInitialServerUrl(server),
      );
      return;
    }
    final client = ApiClient(serverUrl: server, token: token);
    try {
      final profile = await client.me();
      state = AuthState(
        status: AuthStatus.authenticated,
        profile: profile,
        serverUrl: ApiClient.normalizeServerUrl(server),
        token: token,
      );
    } on ApiException catch (error) {
      if (_rejected(error)) {
        await _storage.clear();
        state = AuthState(
          status: AuthStatus.unauthenticated,
          serverUrl: server,
          error: 'That token is no longer valid. Sign in again with a fresh token.',
        );
      } else {
        _staySignedInOffline(
          server: server,
          token: token,
          message: error.message,
        );
      }
    } catch (_) {
      _staySignedInOffline(server: server, token: token);
    } finally {
      client.close();
    }
  }

  /// Keeps a valid-but-unverified token, so an unreachable server never sends
  /// the user back to onboarding. Validation is retried in the background.
  void _staySignedInOffline({
    required String server,
    required String token,
    String message = '',
    Duration delay = const Duration(seconds: 5),
  }) {
    state = AuthState(
      status: AuthStatus.authenticated,
      serverUrl: ApiClient.normalizeServerUrl(server),
      token: token,
      error: message,
      offline: true,
    );
    _scheduleRevalidate(delay);
  }

  void _scheduleRevalidate(Duration delay) {
    _revalidateTimer?.cancel();
    _revalidateTimer = Timer(delay, _revalidate);
  }

  Future<void> _revalidate() async {
    if (_revalidating) return;
    if (state.status != AuthStatus.authenticated || !state.offline) return;
    final server = state.serverUrl;
    final token = state.token;
    if (server.isEmpty || token.isEmpty) return;
    _revalidating = true;
    final client = ApiClient(serverUrl: server, token: token);
    try {
      final profile = await client.me();
      if (state.status != AuthStatus.authenticated || state.token != token) {
        return;
      }
      state = state.copyWith(profile: profile, offline: false, error: '');
    } on ApiException catch (error) {
      if (_rejected(error)) {
        await _handleUnauthorized();
        return;
      }
      if (state.status == AuthStatus.authenticated && state.token == token) {
        _scheduleRevalidate(const Duration(seconds: 30));
      }
    } catch (_) {
      if (state.status == AuthStatus.authenticated && state.token == token) {
        _scheduleRevalidate(const Duration(seconds: 30));
      }
    } finally {
      _revalidating = false;
      client.close();
    }
  }

  /// Central sign-out for a revoked token. Called by [ApiClient] whenever any
  /// request answers 401, so one expiry produces one sign-out instead of a
  /// separate error on every screen.
  Future<void> handleUnauthorized() => _handleUnauthorized();

  Future<void> _handleUnauthorized() async {
    if (_expiring || state.status != AuthStatus.authenticated) return;
    _expiring = true;
    _revalidateTimer?.cancel();
    try {
      await _storage.clear();
      state = const AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: defaultServerUrl,
        error: 'Your session expired. Sign in again with a fresh token.',
      );
    } finally {
      _expiring = false;
    }
  }

  Future<bool> signIn(
    String rawServer,
    String rawToken, {
    http.Client? client,
  }) async {
    final server = ApiClient.normalizeServerUrl(rawServer);
    final token = rawToken.trim();
    _revalidateTimer?.cancel();
    if (server.isEmpty || token.isEmpty) {
      state = state.copyWith(
        error: 'Enter your shelf address and a personal API token.',
      );
      return false;
    }
    state = state.copyWith(error: '', serverUrl: server, token: token);
    final apiClient = ApiClient(
      serverUrl: server,
      token: token,
      client: client,
    );
    try {
      final profile = await apiClient.me();
      await _storage.save(server, token);
      state = AuthState(
        status: AuthStatus.authenticated,
        profile: profile,
        serverUrl: server,
        token: token,
      );
      return true;
    } on ApiException catch (error) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        token: '',
        error: error.message,
      );
      return false;
    } catch (_) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        token: '',
        error: 'Could not reach that server. Check the address and try again.',
      );
      return false;
    } finally {
      if (client == null) apiClient.close();
    }
  }

  /// Signs in with the public demo account advertised by the server. The
  /// config request is unauthenticated and no stored token is ever reused.
  Future<bool> signInWithDemo(String rawServer, {http.Client? client}) async {
    final server = ApiClient.normalizeServerUrl(rawServer);
    if (server.isEmpty) {
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        error: 'Enter your shelf address to try the demo.',
      );
      return false;
    }
    state = state.copyWith(error: '', serverUrl: server);
    AuthConfig config;
    try {
      config = await ApiClient.fetchAuthConfig(server, client: client);
    } on ApiException catch (error) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: error.message.isEmpty
            ? 'Could not load the demo account. Try again in a moment.'
            : error.message,
      );
      return false;
    } catch (_) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: 'Could not load the demo account. Try again in a moment.',
      );
      return false;
    }
    if (!config.demo.enabled || !config.demo.hasToken) {
      state = AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: 'The demo account is not available on this server.',
      );
      return false;
    }
    return signIn(server, config.demo.token, client: client);
  }

  Future<void> signOut() async {
    _revalidateTimer?.cancel();
    await _storage.clear();
    state = const AuthState(
      status: AuthStatus.unauthenticated,
      serverUrl: defaultServerUrl,
    );
  }

  /// Deletes the server account and only then clears the local token. If the
  /// request fails the credentials stay so the user can retry.
  Future<void> deleteAccount() async {
    final client = ApiClient(serverUrl: state.serverUrl, token: state.token);
    try {
      await client.deleteAccount();
    } finally {
      client.close();
    }
    _revalidateTimer?.cancel();
    await _storage.clear();
    state = const AuthState(
      status: AuthStatus.unauthenticated,
      serverUrl: defaultServerUrl,
    );
  }

  void clearError() {
    if (state.error.isNotEmpty) state = state.copyWith(error: '');
  }
}
