import 'dart:async';

import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'auth/auth_controller.dart';
import 'notifications/notification_providers.dart';
import 'notifications/push_service.dart';
import 'screens/home_shell.dart';
import 'screens/onboarding_screen.dart';
import 'theme/shelf_theme.dart';
import 'theme/theme_controller.dart';

class ShelfApp extends ConsumerStatefulWidget {
  const ShelfApp({super.key});

  @override
  ConsumerState<ShelfApp> createState() => _ShelfAppState();
}

class _ShelfAppState extends ConsumerState<ShelfApp> {
  final _messengerKey = GlobalKey<ScaffoldMessengerState>();

  /// The push service whose streams are currently wired up.
  PushService? _push;
  StreamSubscription<RemoteMessage>? _foregroundSub;
  StreamSubscription<RemoteMessage>? _openedSub;

  @override
  void initState() {
    super.initState();
    // A session restored before the first frame would otherwise never reach
    // the listener below.
    scheduleMicrotask(() {
      if (!mounted) return;
      if (ref.read(authControllerProvider).status == AuthStatus.authenticated) {
        unawaited(_startPush());
      }
    });
  }

  @override
  void dispose() {
    _foregroundSub?.cancel();
    _openedSub?.cancel();
    super.dispose();
  }

  /// Starts Firebase for the signed-in device and listens for messages. A
  /// server without push configuration leaves this a silent no-op.
  Future<void> _startPush() async {
    final service = ref.read(pushServiceProvider);
    if (identical(service, _push)) return;
    await _stopPush();
    _push = service;
    await service.ensureEnabled();
    if (!mounted || !identical(ref.read(pushServiceProvider), service)) return;
    _foregroundSub = service.foregroundMessages.listen(_announce);
    _openedSub = service.openedMessages.listen(_announce);
    final initial = await service.initialMessage();
    if (initial != null && mounted) _announce(initial);
  }

  Future<void> _stopPush() async {
    await _foregroundSub?.cancel();
    await _openedSub?.cancel();
    _foregroundSub = null;
    _openedSub = null;
    _push = null;
  }

  /// Foreground notifications are shown as an in-app banner: the system tray
  /// does not draw them while the app is open.
  void _announce(RemoteMessage message) {
    final title = message.notification?.title ?? message.data['title'] ?? '';
    final body = message.notification?.body ?? message.data['body'] ?? '';
    if (title.isEmpty && body.isEmpty) return;
    _messengerKey.currentState?.showSnackBar(
      SnackBar(
        content: Text(
          [title, body].where((value) => value.isNotEmpty).join(' · '),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final auth = ref.watch(authControllerProvider);
    final mode = ref.watch(themeControllerProvider);
    // Firebase can only talk to the server once a token exists; signing in
    // starts it and signing out releases the streams again.
    ref.listen(authControllerProvider, (previous, next) {
      if (next.status == AuthStatus.authenticated) {
        unawaited(_startPush());
      } else if (next.status == AuthStatus.unauthenticated) {
        unawaited(_stopPush());
      }
    });
    return MaterialApp(
      title: 'The Shelf',
      debugShowCheckedModeBanner: false,
      scaffoldMessengerKey: _messengerKey,
      theme: ShelfTheme.light(),
      darkTheme: ShelfTheme.dark(),
      themeMode: mode,
      home: switch (auth.status) {
        AuthStatus.loading => const _SplashScreen(),
        AuthStatus.unauthenticated => const OnboardingScreen(),
        AuthStatus.authenticated => const HomeShell(),
      },
    );
  }
}

class _SplashScreen extends StatelessWidget {
  const _SplashScreen();

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Scaffold(
      body: Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Container(
              width: 72,
              height: 72,
              decoration: BoxDecoration(
                color: scheme.primary,
                borderRadius: BorderRadius.circular(20),
              ),
              alignment: Alignment.center,
              child: Text(
                'S',
                style: Theme.of(context).textTheme.displaySmall?.copyWith(
                  color: scheme.onPrimary,
                  fontFamily: 'Newsreader',
                  fontWeight: FontWeight.w600,
                ),
              ),
            ),
            const SizedBox(height: 20),
            Text('The Shelf', style: Theme.of(context).textTheme.headlineSmall),
            const SizedBox(height: 8),
            Text(
              'Opening the curtains…',
              style: Theme.of(context).textTheme.bodyMedium,
            ),
            const SizedBox(height: 24),
            SizedBox(
              width: 20,
              height: 20,
              child: CircularProgressIndicator(
                strokeWidth: 2,
                color: scheme.primary,
              ),
            ),
          ],
        ),
      ),
    );
  }
}
