import 'dart:async';

import 'package:firebase_core/firebase_core.dart';
import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter/foundation.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../api/api_client.dart';
import '../api/api_exception.dart';
import 'push_config.dart';

/// Shared-preferences key for the user's notification choice: absent means
/// never chosen, `true` means switched on, `false` means explicitly off.
const String notificationsEnabledKey = 'notifications.enabled';

/// The app's version, passed by the Flutter tool from pubspec.yaml.
const String _appVersion = String.fromEnvironment(
  'APP_VERSION',
  defaultValue: 'unknown',
);

/// Registered before `runApp`. It does nothing but log: a notification message
/// is drawn by the system tray, and data messages are handled when the app
/// opens.
@pragma('vm:entry-point')
Future<void> firebaseMessagingBackgroundHandler(RemoteMessage message) async {
  debugPrint('Push message received in the background: ${message.messageId}');
}

/// The Firebase operations push uses, behind a seam so the choice logic can be
/// tested without a device.
abstract class PushBackend {
  bool get isInitialized;
  Future<void> initialize(PushConfig config);
  Future<AuthorizationStatus> requestPermission();
  Future<String?> getToken();
  Future<void> deleteToken();
  Future<RemoteMessage?> getInitialMessage();
  Stream<RemoteMessage> get onMessage;
  Stream<RemoteMessage> get onMessageOpenedApp;
  Stream<String> get onTokenRefresh;
}

class _FirebasePushBackend implements PushBackend {
  @override
  bool get isInitialized => Firebase.apps.isNotEmpty;

  @override
  Future<void> initialize(PushConfig config) async {
    try {
      await Firebase.initializeApp(
        options: FirebaseOptions(
          apiKey: config.apiKey,
          appId: config.appId,
          messagingSenderId: config.messagingSenderId,
          projectId: config.projectId,
        ),
      );
    } on FirebaseException catch (error) {
      // A second call while the first one still runs is harmless.
      if (error.code != 'duplicate-app') rethrow;
    }
  }

  @override
  Future<AuthorizationStatus> requestPermission() async {
    final settings = await FirebaseMessaging.instance.requestPermission();
    return settings.authorizationStatus;
  }

  @override
  Future<String?> getToken() async {
    // The backend registers FCM registration tokens, which the newer
    // FID-based API does not return.
    // ignore: deprecated_member_use
    return FirebaseMessaging.instance.getToken();
  }

  @override
  Future<void> deleteToken() async {
    // The backend registers FCM registration tokens, which the newer
    // FID-based API does not return.
    // ignore: deprecated_member_use
    await FirebaseMessaging.instance.deleteToken();
  }

  @override
  Future<RemoteMessage?> getInitialMessage() =>
      FirebaseMessaging.instance.getInitialMessage();

  @override
  Stream<RemoteMessage> get onMessage => FirebaseMessaging.onMessage;

  @override
  Stream<RemoteMessage> get onMessageOpenedApp =>
      FirebaseMessaging.onMessageOpenedApp;

  @override
  Stream<String> get onTokenRefresh =>
      // ignore: deprecated_member_use
      FirebaseMessaging.instance.onTokenRefresh;
}

/// Starts Firebase Cloud Messaging from configuration fetched at runtime, so
/// no google-services.json is needed in the build.
class PushService {
  PushService(this._api, {PushBackend? backend})
    : _backend = backend ?? _FirebasePushBackend();

  final ApiClient _api;
  final PushBackend _backend;

  final _foreground = StreamController<RemoteMessage>.broadcast();
  final _opened = StreamController<RemoteMessage>.broadcast();

  StreamSubscription<RemoteMessage>? _foregroundSub;
  StreamSubscription<RemoteMessage>? _openedSub;
  StreamSubscription<String>? _tokenRefreshSub;
  Future<bool>? _starting;
  Future<bool>? _ensuring;

  /// Messages that arrive while the app is in the foreground.
  Stream<RemoteMessage> get foregroundMessages => _foreground.stream;

  /// Messages whose notification was tapped while the app was running.
  Stream<RemoteMessage> get openedMessages => _opened.stream;

  String get platform => switch (defaultTargetPlatform) {
    TargetPlatform.android => 'android',
    _ => defaultTargetPlatform.name.toLowerCase(),
  };

  /// A label the server can show in its device list.
  String get deviceName => switch (defaultTargetPlatform) {
    TargetPlatform.android => 'Android device',
    _ => defaultTargetPlatform.name,
  };

  /// Reads `/push/config`; a missing or unreachable endpoint means push is not
  /// offered on this server, which is never an error the UI has to show.
  Future<PushConfig?> fetchConfig() async {
    try {
      return await _api.pushConfig();
    } catch (error) {
      debugPrint('Push configuration could not be read: $error');
      return null;
    }
  }

  /// Turns notifications on the first time the user signs in, unless they
  /// previously switched them off. A stored `true` only restores Firebase; a
  /// stored `false` is an explicit opt-out that is never overridden. Calls
  /// share one running attempt so the permission prompt appears at most once.
  Future<bool> ensureEnabled() {
    final pending = _ensuring;
    if (pending != null) return pending;
    final future = _ensureEnabled().whenComplete(() => _ensuring = null);
    _ensuring = future;
    return future;
  }

  Future<bool> _ensureEnabled() async {
    final choice = await _readChoice();
    if (choice == false) return false;
    if (choice == true) return prepare();
    return enable();
  }

  /// Restores Firebase for a device that had notifications switched on, so a
  /// tap that launched the app and token rotation keep working after a restart.
  Future<bool> prepare() async {
    final choice = await _readChoice();
    if (_backend.isInitialized) {
      _listen();
      if (choice == true) _listenTokenRefresh();
      return true;
    }
    if (choice != true) return false;
    final config = await fetchConfig();
    if (config == null || !config.usable) return false;
    final started = await _initialize(config);
    if (!started) return false;
    _listenTokenRefresh();
    // Refresh the server's copy on launch: a token that rotated while the app
    // was closed may have been auto-disabled after FCM rejected it.
    final token = await _token();
    if (token != null) unawaited(_register(token));
    return true;
  }

  /// Turns notifications on: starts Firebase, asks for permission, registers
  /// this device's token and remembers the choice. Returns false when the
  /// server has no usable configuration, permission is denied, or the token
  /// cannot be obtained.
  Future<bool> enable() async {
    final config = await fetchConfig();
    if (config == null || !config.usable) return false;
    if (!await _initialize(config)) return false;

    AuthorizationStatus? status;
    try {
      status = await _backend.requestPermission();
    } catch (error) {
      debugPrint('Notification permission could not be requested: $error');
    }
    if (status == AuthorizationStatus.denied) {
      await _writeChoice(false);
      return false;
    }

    _listenTokenRefresh();
    final token = await _token();
    if (token == null) return false;
    if (!await _register(token)) return false;
    await _writeChoice(true);
    return true;
  }

  /// Turns notifications off: removes the token from the server and from
  /// Firebase, then remembers the explicit opt-out.
  Future<void> disable() async {
    final token = await _token();
    if (token != null) {
      try {
        await _api.unregisterDevice(token);
      } catch (error) {
        debugPrint('Push token could not be removed from the server: $error');
      }
    }
    await _tokenRefreshSub?.cancel();
    _tokenRefreshSub = null;
    try {
      if (_backend.isInitialized) await _backend.deleteToken();
    } catch (error) {
      debugPrint('Push token could not be deleted: $error');
    }
    await _writeChoice(false);
  }

  /// The stored choice, but only true while the server still offers push.
  /// A configuration the caller already fetched can be passed in.
  Future<bool> isEnabled({PushConfig? config}) async {
    if (await _readChoice() != true) return false;
    final resolved = config ?? await fetchConfig();
    return resolved?.usable ?? false;
  }

  /// The notification that launched the app, if it was opened from one.
  Future<RemoteMessage?> initialMessage() async {
    if (!_backend.isInitialized) return null;
    try {
      return await _backend.getInitialMessage();
    } catch (error) {
      debugPrint('Launching notification could not be read: $error');
      return null;
    }
  }

  void dispose() {
    _foregroundSub?.cancel();
    _openedSub?.cancel();
    _tokenRefreshSub?.cancel();
    _foreground.close();
    _opened.close();
  }

  Future<bool> _initialize(PushConfig config) {
    final pending = _starting;
    if (pending != null) return pending;
    final future = _start(config);
    _starting = future;
    return future;
  }

  Future<bool> _start(PushConfig config) async {
    try {
      await _backend.initialize(config);
    } catch (error) {
      debugPrint('Firebase could not start: $error');
      _starting = null;
      return false;
    }

    _listen();
    return true;
  }

  void _listen() {
    _foregroundSub ??= _backend.onMessage.listen(_foreground.add);
    _openedSub ??= _backend.onMessageOpenedApp.listen(_opened.add);
  }

  /// Token rotation is only subscribed once permission allows registration.
  void _listenTokenRefresh() {
    _tokenRefreshSub ??= _backend.onTokenRefresh.listen(
      (token) => unawaited(_register(token)),
    );
  }

  Future<String?> _token() async {
    if (!_backend.isInitialized) return null;
    try {
      final token = await _backend.getToken();
      final value = token?.trim() ?? '';
      return value.isEmpty ? null : value;
    } catch (error) {
      debugPrint('Push token could not be read: $error');
      return null;
    }
  }

  Future<bool> _register(String token) async {
    try {
      await _api.registerDevice(
        token: token,
        platform: platform,
        deviceName: deviceName,
        appVersion: _appVersion,
      );
      return true;
    } on ApiException catch (error) {
      debugPrint('Push token could not be registered: ${error.message}');
      return false;
    } catch (error) {
      debugPrint('Push token could not be registered: $error');
      return false;
    }
  }

  Future<bool?> _readChoice() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      return prefs.getBool(notificationsEnabledKey);
    } catch (_) {
      return false;
    }
  }

  Future<void> _writeChoice(bool value) async {
    try {
      final prefs = await SharedPreferences.getInstance();
      await prefs.setBool(notificationsEnabledKey, value);
    } catch (error) {
      debugPrint('Notification setting could not be saved: $error');
    }
  }
}
