import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../auth/auth_controller.dart';
import '../providers.dart';
import 'push_service.dart';

final pushServiceProvider = Provider<PushService>((ref) {
  final service = PushService(ref.watch(apiClientProvider));
  ref.onDispose(service.dispose);
  return service;
});

/// What the settings switch may offer.
class PushState {
  const PushState({
    this.available = false,
    this.enabled = false,
    this.busy = false,
    this.error = '',
  });

  /// The server sent a complete Firebase configuration.
  final bool available;
  final bool enabled;

  /// A change is being applied.
  final bool busy;
  final String error;

  PushState copyWith({
    bool? available,
    bool? enabled,
    bool? busy,
    String? error,
  }) {
    return PushState(
      available: available ?? this.available,
      enabled: enabled ?? this.enabled,
      busy: busy ?? this.busy,
      error: error ?? this.error,
    );
  }
}

final pushControllerProvider = NotifierProvider<PushController, PushState>(
  PushController.new,
);

class PushController extends Notifier<PushState> {
  @override
  PushState build() {
    // Signing in or out rebuilds the API client; reset and re-read the
    // server's configuration so the toggle never shows a stale choice.
    final auth = ref.watch(authControllerProvider);
    if (auth.status != AuthStatus.authenticated) {
      return const PushState();
    }
    scheduleMicrotask(refresh);
    return const PushState();
  }

  PushService get _service => ref.read(pushServiceProvider);

  /// Asks the server whether push is configured and reads the saved choice.
  /// A first sign-in auto-enables unless the user opted out; waiting on the
  /// same single-flight call keeps the toggle in step with startup. Any
  /// failure leaves the toggle hidden rather than raising an error.
  Future<void> refresh() async {
    await _service.ensureEnabled();
    final config = await _service.fetchConfig();
    final available = config?.usable ?? false;
    final enabled = available && await _service.isEnabled(config: config);
    state = PushState(available: available, enabled: enabled);
  }

  Future<void> setEnabled(bool value) async {
    if (state.busy || !state.available) return;
    state = state.copyWith(busy: true, error: '');
    if (value) {
      final started = await _service.enable();
      if (!started) {
        state = state.copyWith(
          busy: false,
          enabled: false,
          error: 'Notifications could not be turned on. Try again later.',
        );
        return;
      }
      state = state.copyWith(busy: false, enabled: true);
      return;
    }
    await _service.disable();
    state = state.copyWith(busy: false, enabled: false);
  }
}
