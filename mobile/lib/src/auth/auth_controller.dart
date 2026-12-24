import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:http/http.dart' as http;
import 'package:url_launcher/url_launcher.dart';

import '../api/api_client.dart';
import '../api/api_exception.dart';
import '../api/models.dart';
import '../config.dart';
import 'device_pairing.dart';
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
    this.ssoWaiting = false,
    this.ssoUserCode = '',
    this.ssoVerificationUrl = '',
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

  /// True while the device sign-in flow is waiting for browser approval.
  final bool ssoWaiting;

  /// Short code the user compares in the browser during SSO sign-in.
  final String ssoUserCode;

  /// Full URL (verification_uri_complete) to reopen in the browser.
  final String ssoVerificationUrl;

  /// Base verification page shown in the pairing instructions.
  String get ssoVerificationBaseUrl =>
      pairingVerificationUri(ssoVerificationUrl);

  AuthState copyWith({
    AuthStatus? status,
    UserProfile? profile,
    String? serverUrl,
    String? token,
    String? error,
    bool? offline,
    bool? ssoWaiting,
    String? ssoUserCode,
    String? ssoVerificationUrl,
  }) {
    return AuthState(
      status: status ?? this.status,
      profile: profile ?? this.profile,
      serverUrl: serverUrl ?? this.serverUrl,
      token: token ?? this.token,
      error: error ?? this.error,
      offline: offline ?? this.offline,
      ssoWaiting: ssoWaiting ?? this.ssoWaiting,
      ssoUserCode: ssoUserCode ?? this.ssoUserCode,
      ssoVerificationUrl: ssoVerificationUrl ?? this.ssoVerificationUrl,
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
  int _ssoGeneration = 0;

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
          error: 'That sign-in is no longer valid. Sign in again.',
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
    _ssoGeneration++;
    _revalidateTimer?.cancel();
    try {
      await _storage.clear();
      state = const AuthState(
        status: AuthStatus.unauthenticated,
        serverUrl: defaultServerUrl,
        error: 'Your sign-in expired. Sign in again.',
      );
    } finally {
      _expiring = false;
    }
  }

  Future<bool> signIn(
    String rawServer,
    String rawToken, {
    http.Client? client,
  }) {
    // A manual sign-in invalidates any SSO flow still polling in the
    // background so it cannot overwrite the fresh session.
    _ssoGeneration++;
    return _performSignIn(rawServer, rawToken, client: client);
  }

  Future<bool> _performSignIn(
    String rawServer,
    String rawToken, {
    http.Client? client,
    bool Function()? stillCurrent,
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
      if (stillCurrent != null && !stillCurrent()) return false;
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
    _ssoGeneration++;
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

  /// Browser-based SSO sign-in using the OAuth device flow: start a device
  /// request, open the verification page, then poll for the issued token.
  /// Every failure is surfaced through [AuthState.error]; this never throws.
  Future<bool> signInWithSso(
    String rawServer, {
    String deviceName = 'The Shelf Android',
    http.Client? client,
    Future<bool> Function(Uri uri)? launch,
    Duration? pollInterval,
  }) async {
    try {
      return await _signInWithSso(
        rawServer,
        deviceName: deviceName,
        client: client,
        launch: launch,
        pollInterval: pollInterval,
      );
    } catch (_) {
      if (state.status != AuthStatus.authenticated) {
        state = state.copyWith(
          error: 'Could not start SSO sign-in. Try again.',
          ssoWaiting: false,
          ssoUserCode: '',
          ssoVerificationUrl: '',
        );
      }
      return false;
    }
  }

  Future<bool> _signInWithSso(
    String rawServer, {
    required String deviceName,
    http.Client? client,
    Future<bool> Function(Uri uri)? launch,
    Duration? pollInterval,
  }) async {
    final server = ApiClient.normalizeServerUrl(rawServer);
    if (server.isEmpty) {
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        error: 'Enter your shelf address to sign in.',
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    }
    final generation = ++_ssoGeneration;
    _revalidateTimer?.cancel();
    state = state.copyWith(
      status: AuthStatus.unauthenticated,
      serverUrl: server,
      token: '',
      error: '',
      ssoWaiting: false,
      ssoUserCode: '',
      ssoVerificationUrl: '',
    );
    bool stale() => generation != _ssoGeneration;

    AuthConfig config;
    try {
      config = await ApiClient.fetchAuthConfig(server, client: client);
    } on ApiException catch (error) {
      if (stale()) return false;
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: error.message.isEmpty
            ? 'Could not load the sign-in options. Try again in a moment.'
            : error.message,
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    } catch (_) {
      if (stale()) return false;
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: 'Could not load the sign-in options. Try again in a moment.',
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    }
    if (stale()) return false;
    if (!config.sso.enabled) {
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: "SSO sign-in isn't available on this server. Use a personal API token instead.",
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    }

    DeviceAuthStart start;
    try {
      start = await ApiClient.startDeviceAuth(
        server,
        deviceName: deviceName,
        client: client,
      );
    } on ApiException catch (error) {
      if (stale()) return false;
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: error.message.isEmpty
            ? 'Could not start SSO sign-in. Try again.'
            : error.message,
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    } catch (_) {
      if (stale()) return false;
      state = state.copyWith(
        status: AuthStatus.unauthenticated,
        serverUrl: server,
        error: 'Could not start SSO sign-in. Try again.',
        ssoWaiting: false,
        ssoUserCode: '',
        ssoVerificationUrl: '',
      );
      return false;
    }
    if (stale()) return false;
    state = state.copyWith(
      status: AuthStatus.unauthenticated,
      serverUrl: server,
      ssoWaiting: true,
      ssoUserCode: start.userCode,
      ssoVerificationUrl: start.verificationUriComplete,
      error: '',
    );

    final launcher =
        launch ??
        (Uri target) => launchUrl(target, mode: LaunchMode.externalApplication);
    var launched = false;
    final targetUri = Uri.tryParse(start.verificationUriComplete);
    if (targetUri != null) {
      try {
        launched = await launcher(targetUri);
      } catch (_) {
        launched = false;
      }
    }
    if (stale()) return false;
    if (!launched) {
      state = state.copyWith(
        error:
            'Could not open your browser. Tap "Open browser again" to retry.',
      );
    }

    final intervalSeconds = start.interval < 1 ? 1 : start.interval;
    var pollDelay = pollInterval ?? Duration(seconds: intervalSeconds);
    final deadline = DateTime.now().add(Duration(seconds: start.expiresIn));
    var networkFailures = 0;

    while (true) {
      if (stale()) return false;
      if (!DateTime.now().isBefore(deadline)) break;
      try {
        final token = await ApiClient.pollDeviceAuth(
          server,
          start.deviceCode,
          client: client,
        );
        if (stale()) return false;
        networkFailures = 0;
        final signedIn = await _performSignIn(
          server,
          token,
          client: client,
          stillCurrent: () => !stale(),
        );
        if (!signedIn) return false;
        if (stale()) {
          // A cancel landed while the token was being validated. Remove the
          // just-saved credential unless another sign-in replaced it.
          final saved = await _storage.readToken();
          if (saved == token) await _storage.clear();
          state = AuthState(
            status: AuthStatus.unauthenticated,
            serverUrl: server,
          );
          return false;
        }
        return true;
      } on ApiException catch (error) {
        if (stale()) return false;
        switch (error.code) {
          case 'authorization_pending':
            break;
          case 'slow_down':
            pollDelay += const Duration(seconds: 5);
            break;
          case 'access_denied':
            state = state.copyWith(
              status: AuthStatus.unauthenticated,
              serverUrl: server,
              error: 'The sign-in request was cancelled in the browser.',
              ssoWaiting: false,
              ssoUserCode: '',
              ssoVerificationUrl: '',
            );
            return false;
          case 'expired_token':
            state = state.copyWith(
              status: AuthStatus.unauthenticated,
              serverUrl: server,
              error: 'The sign-in request expired. Start again.',
              ssoWaiting: false,
              ssoUserCode: '',
              ssoVerificationUrl: '',
            );
            return false;
          case 'invalid_grant':
            state = state.copyWith(
              status: AuthStatus.unauthenticated,
              serverUrl: server,
              error: 'The sign-in request is no longer valid. Start again.',
              ssoWaiting: false,
              ssoUserCode: '',
              ssoVerificationUrl: '',
            );
            return false;
          default:
            // Transient failure: keep polling until the deadline.
            break;
        }
      } catch (_) {
        if (stale()) return false;
        networkFailures++;
      }
      if (stale()) return false;
      final remaining = deadline.difference(DateTime.now());
      if (remaining <= Duration.zero) break;
      var wait = pollDelay;
      if (networkFailures > 2) {
        // Transient network failures back off up to 30 seconds.
        final factor = 1 << (networkFailures - 2).clamp(0, 4);
        final backoff = Duration(seconds: 2 * factor);
        if (backoff > wait) wait = backoff;
        if (wait > const Duration(seconds: 30)) {
          wait = const Duration(seconds: 30);
        }
      }
      final sleepFor = wait > remaining ? remaining : wait;
      await Future<void>.delayed(sleepFor);
    }
    if (stale()) return false;
    state = state.copyWith(
      status: AuthStatus.unauthenticated,
      serverUrl: server,
      error: "Sign-in wasn't approved in time. Try again.",
      ssoWaiting: false,
      ssoUserCode: '',
      ssoVerificationUrl: '',
    );
    return false;
  }

  /// Stops a pending SSO sign-in flow. Any in-flight poll loop exits without
  /// touching the state.
  Future<void> cancelSso() async {
    _ssoGeneration++;
    state = state.copyWith(
      status: AuthStatus.unauthenticated,
      error: '',
      ssoWaiting: false,
      ssoUserCode: '',
      ssoVerificationUrl: '',
    );
  }

  /// Reopens the verification page for the current SSO sign-in attempt.
  Future<bool> openSsoBrowser({Future<bool> Function(Uri uri)? launch}) async {
    final raw = state.ssoVerificationUrl;
    if (raw.isEmpty) return false;
    final uri = Uri.tryParse(raw);
    final launcher =
        launch ??
        (Uri target) => launchUrl(target, mode: LaunchMode.externalApplication);
    var opened = false;
    if (uri != null) {
      try {
        opened = await launcher(uri);
      } catch (_) {
        opened = false;
      }
    }
    if (!opened) {
      state = state.copyWith(error: 'Could not open your browser. Try again.');
      return false;
    }
    state = state.copyWith(error: '');
    return true;
  }

  Future<void> signOut() async {
    _ssoGeneration++;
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
    _ssoGeneration++;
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
