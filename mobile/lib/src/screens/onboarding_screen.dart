import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../auth/auth_controller.dart';
import '../auth/device_pairing.dart';
import '../theme/theme_controller.dart';
import '../theme/tokens.dart';
import '../widgets/common.dart';

class OnboardingScreen extends ConsumerStatefulWidget {
  const OnboardingScreen({super.key});

  @override
  ConsumerState<OnboardingScreen> createState() => _OnboardingScreenState();
}

class _OnboardingScreenState extends ConsumerState<OnboardingScreen> {
  late final TextEditingController _server;
  final _token = TextEditingController();
  String? _pending;
  String? _ssoAction;
  bool _tokenVisible = false;

  bool get _busy => _pending != null;

  @override
  void initState() {
    super.initState();
    _server = TextEditingController(
      text: ref.read(authControllerProvider).serverUrl,
    );
  }

  @override
  void dispose() {
    _server.dispose();
    _token.dispose();
    super.dispose();
  }

  Future<void> _signInWithSso() async {
    if (_busy) return;
    FocusScope.of(context).unfocus();
    setState(() => _pending = 'sso');
    await ref.read(authControllerProvider.notifier).signInWithSso(_server.text);
    if (mounted) setState(() => _pending = null);
  }

  Future<void> _openSsoBrowser() async {
    if (_ssoAction != null) return;
    setState(() => _ssoAction = 'open');
    await ref.read(authControllerProvider.notifier).openSsoBrowser();
    if (mounted) setState(() => _ssoAction = null);
  }

  Future<void> _cancelSso() async {
    if (_ssoAction != null) return;
    setState(() => _ssoAction = 'cancel');
    await ref.read(authControllerProvider.notifier).cancelSso();
    if (mounted) setState(() => _ssoAction = null);
  }

  Future<void> _copySsoCode() async {
    final code = ref.read(authControllerProvider).ssoUserCode;
    if (code.isEmpty) return;
    await Clipboard.setData(ClipboardData(text: code));
    if (mounted) showShelfSnack(context, 'Code copied');
  }

  Future<void> _connect() async {
    if (_busy) return;
    FocusScope.of(context).unfocus();
    setState(() => _pending = 'token');
    final ok = await ref
        .read(authControllerProvider.notifier)
        .signIn(_server.text, _token.text);
    if (mounted) {
      setState(() => _pending = null);
      if (!ok) {
        final message = ref.read(authControllerProvider).error;
        if (message.isNotEmpty) showShelfSnack(context, message, error: true);
      }
    }
  }

  Future<void> _tryDemo() async {
    if (_busy) return;
    FocusScope.of(context).unfocus();
    setState(() => _pending = 'demo');
    final ok = await ref
        .read(authControllerProvider.notifier)
        .signInWithDemo(_server.text);
    if (mounted) {
      setState(() => _pending = null);
      if (!ok) {
        final message = ref.read(authControllerProvider).error;
        if (message.isNotEmpty) showShelfSnack(context, message, error: true);
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final auth = ref.watch(authControllerProvider);
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final locked = _busy || auth.ssoWaiting;
    return Scaffold(
      body: LayoutBuilder(
        builder: (context, constraints) {
          final wide = constraints.maxWidth > 700;
          final heroHeight = wide
              ? 330.0
              : (constraints.maxHeight * .44).clamp(280.0, 390.0);
          return SingleChildScrollView(
            child: ConstrainedBox(
              constraints: BoxConstraints(minHeight: constraints.maxHeight),
              child: Column(
                children: [
                  Container(
                    height: heroHeight,
                    width: double.infinity,
                    decoration: BoxDecoration(
                      gradient: LinearGradient(
                        begin: Alignment.topLeft,
                        end: Alignment.bottomRight,
                        colors: isDark
                            ? [const Color(0xFF1E3A2F), ShelfColors.night]
                            : [ShelfColors.greenDeep, ShelfColors.green],
                      ),
                    ),
                    child: Stack(
                      children: [
                        Positioned(
                          right: -70,
                          bottom: -90,
                          child: Container(
                            width: 240,
                            height: 240,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              border: Border.all(
                                color: Colors.white.withValues(alpha: .12),
                                width: 1,
                              ),
                            ),
                          ),
                        ),
                        Positioned(
                          left: -40,
                          top: 70,
                          child: Container(
                            width: 130,
                            height: 130,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              color: ShelfColors.brass.withValues(alpha: .12),
                            ),
                          ),
                        ),
                        SafeArea(
                          child: Padding(
                            padding: EdgeInsets.symmetric(
                              horizontal: wide ? 48 : 24,
                              vertical: 12,
                            ),
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Row(
                                  children: [
                                    const ShelfLogo(size: 40, onDark: true),
                                    const SizedBox(width: 12),
                                    Text(
                                      'The Shelf',
                                      style: TextStyle(
                                        fontFamily: 'Newsreader',
                                        fontSize: 24,
                                        fontWeight: FontWeight.w600,
                                        color: ShelfColors.cream,
                                      ),
                                    ),
                                    const Spacer(),
                                    IconButton(
                                      tooltip: isDark
                                          ? 'Use light theme'
                                          : 'Use dark theme',
                                      onPressed: () => ref
                                          .read(
                                            themeControllerProvider.notifier,
                                          )
                                          .set(
                                            isDark
                                                ? ThemeMode.light
                                                : ThemeMode.dark,
                                          ),
                                      icon: Icon(
                                        isDark
                                            ? Icons.light_mode_outlined
                                            : Icons.dark_mode_outlined,
                                        color: ShelfColors.cream.withValues(
                                          alpha: .85,
                                        ),
                                      ),
                                    ),
                                  ],
                                ),
                                const Spacer(),
                                Text(
                                  'YOUR COLLECTION, CONSIDERED',
                                  style: TextStyle(
                                    color: ShelfColors.cream.withValues(
                                      alpha: .62,
                                    ),
                                    fontSize: 10,
                                    letterSpacing: 2,
                                    fontWeight: FontWeight.w600,
                                  ),
                                ),
                                const SizedBox(height: 10),
                                Text(
                                  'Every game.\nOne quiet shelf.',
                                  style: TextStyle(
                                    fontFamily: 'Newsreader',
                                    fontSize: wide ? 50 : 40,
                                    height: 1.02,
                                    letterSpacing: -.6,
                                    fontWeight: FontWeight.w500,
                                    color: ShelfColors.cream,
                                  ),
                                ),
                                const SizedBox(height: 12),
                                Text(
                                  'The games you own, the plays you remember, and the ones still waiting for their first outing.',
                                  style: TextStyle(
                                    color: ShelfColors.cream.withValues(
                                      alpha: .76,
                                    ),
                                    fontSize: 13.5,
                                    height: 1.4,
                                  ),
                                ),
                                const SizedBox(height: 16),
                              ],
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                  Container(
                    width: double.infinity,
                    transform: Matrix4.translationValues(0, -22, 0),
                    padding: EdgeInsets.fromLTRB(
                      wide ? 48 : 22,
                      28,
                      wide ? 48 : 22,
                      28,
                    ),
                    decoration: BoxDecoration(
                      color: scheme.surface,
                      borderRadius: const BorderRadius.vertical(
                        top: Radius.circular(28),
                      ),
                    ),
                    child: Center(
                      child: ConstrainedBox(
                        constraints: const BoxConstraints(maxWidth: 460),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Eyebrow('Welcome back'),
                            const SizedBox(height: 8),
                            Text(
                              'Sign in to your shelf',
                              style: Theme.of(context).textTheme.headlineMedium,
                            ),
                            const SizedBox(height: 8),
                            Text(
                              'Use the default instance below, or enter another self-hosted Board Games server.',
                              style: Theme.of(context).textTheme.bodyMedium
                                  ?.copyWith(
                                    color: scheme.onSurfaceVariant,
                                    height: 1.45,
                                  ),
                            ),
                            const SizedBox(height: 24),
                            TextField(
                              controller: _server,
                              keyboardType: TextInputType.url,
                              textInputAction: TextInputAction.next,
                              autocorrect: false,
                              decoration: const InputDecoration(
                                labelText: 'Shelf address',
                                hintText: 'https://shelf.example.com',
                                prefixIcon: Icon(Icons.public_outlined),
                              ),
                            ),
                            const SizedBox(height: 14),
                            if (auth.ssoWaiting)
                              _SsoWaitingCard(
                                userCode: auth.ssoUserCode,
                                verificationUri: auth.ssoVerificationBaseUrl,
                                busy: _ssoAction != null,
                                openingBrowser: _ssoAction == 'open',
                                onOpenBrowser: _openSsoBrowser,
                                onCopyCode: _copySsoCode,
                                onCancel: _cancelSso,
                              )
                            else
                              SizedBox(
                                width: double.infinity,
                                child: FilledButton.icon(
                                  onPressed: _busy ? null : _signInWithSso,
                                  icon: _pending == 'sso'
                                      ? const SizedBox(
                                          width: 18,
                                          height: 18,
                                          child: CircularProgressIndicator(
                                            strokeWidth: 2,
                                          ),
                                        )
                                      : const Icon(
                                          Icons.verified_user_outlined,
                                          size: 20,
                                        ),
                                  label: const Text('Sign in with code'),
                                ),
                              ),
                            if (auth.error.isNotEmpty) ...[
                              const SizedBox(height: 14),
                              ErrorView(message: auth.error),
                            ],
                            const SizedBox(height: 22),
                            Row(
                              children: [
                                const Expanded(child: Divider()),
                                Padding(
                                  padding: const EdgeInsets.symmetric(
                                    horizontal: 10,
                                  ),
                                  child: Text(
                                    'Or use a personal API token',
                                    style: Theme.of(context)
                                        .textTheme
                                        .labelSmall
                                        ?.copyWith(
                                          color: scheme.onSurfaceVariant,
                                          letterSpacing: 1,
                                        ),
                                  ),
                                ),
                                const Expanded(child: Divider()),
                              ],
                            ),
                            const SizedBox(height: 14),
                            TextField(
                              controller: _token,
                              obscureText: !_tokenVisible,
                              autocorrect: false,
                              enableSuggestions: false,
                              decoration: InputDecoration(
                                labelText: 'Personal API token',
                                hintText: 'bg_…',
                                prefixIcon: const Icon(Icons.key_outlined),
                                suffixIcon: IconButton(
                                  onPressed: () => setState(
                                    () => _tokenVisible = !_tokenVisible,
                                  ),
                                  icon: Icon(
                                    _tokenVisible
                                        ? Icons.visibility_off_outlined
                                        : Icons.visibility_outlined,
                                  ),
                                  tooltip: _tokenVisible
                                      ? 'Hide token'
                                      : 'Show token',
                                ),
                              ),
                              onSubmitted: (_) => locked ? null : _connect(),
                            ),
                            const SizedBox(height: 14),
                            SizedBox(
                              width: double.infinity,
                              child: OutlinedButton.icon(
                                onPressed: locked ? null : _connect,
                                icon: _pending == 'token'
                                    ? const SizedBox(
                                        width: 18,
                                        height: 18,
                                        child: CircularProgressIndicator(
                                          strokeWidth: 2,
                                        ),
                                      )
                                    : const Icon(Icons.key_outlined, size: 18),
                                label: const Text('Connect to my shelf'),
                              ),
                            ),
                            const SizedBox(height: 12),
                            SizedBox(
                              width: double.infinity,
                              child: OutlinedButton.icon(
                                onPressed: locked ? null : _tryDemo,
                                icon: _pending == 'demo'
                                    ? const SizedBox(
                                        width: 18,
                                        height: 18,
                                        child: CircularProgressIndicator(
                                          strokeWidth: 2,
                                        ),
                                      )
                                    : const Icon(
                                        Icons.explore_outlined,
                                        size: 18,
                                      ),
                                label: const Text('Try the demo account'),
                              ),
                            ),
                            const SizedBox(height: 8),
                            Text(
                              'Loads a shared sample shelf that may be reset. No token needed.',
                              textAlign: TextAlign.center,
                              style: Theme.of(context).textTheme.bodySmall
                                  ?.copyWith(
                                    color: scheme.onSurfaceVariant,
                                    height: 1.4,
                                  ),
                            ),
                            const SizedBox(height: 18),
                            Container(
                              padding: const EdgeInsets.all(14),
                              decoration: BoxDecoration(
                                color: scheme.surfaceContainerLow,
                                borderRadius: BorderRadius.circular(14),
                                border: Border.all(
                                  color: scheme.outlineVariant,
                                ),
                              ),
                              child: Row(
                                crossAxisAlignment: CrossAxisAlignment.start,
                                children: [
                                  Icon(
                                    Icons.lock_outline,
                                    size: 16,
                                    color: scheme.onSurfaceVariant,
                                  ),
                                  const SizedBox(width: 10),
                                  Expanded(
                                    child: Text(
                                      'Sign in with a 6-character code shown in the app: open the verification page on a signed-in phone or computer and approve the request. The app stays signed in while you use it, or for up to 90 days between visits. Review or revoke devices on the web under Settings → Where you\'re signed in. To use a personal API token instead, create one under Settings → API tokens; it is kept in Android secure storage and sent only to your own server.',
                                      style: Theme.of(context)
                                          .textTheme
                                          .bodySmall
                                          ?.copyWith(
                                            color: scheme.onSurfaceVariant,
                                            height: 1.45,
                                          ),
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                ],
              ),
            ),
          );
        },
      ),
    );
  }
}

class _SsoWaitingCard extends StatelessWidget {
  const _SsoWaitingCard({
    required this.userCode,
    required this.verificationUri,
    required this.busy,
    required this.openingBrowser,
    required this.onOpenBrowser,
    required this.onCopyCode,
    required this.onCancel,
  });

  final String userCode;
  final String verificationUri;
  final bool busy;
  final bool openingBrowser;
  final VoidCallback onOpenBrowser;
  final VoidCallback onCopyCode;
  final VoidCallback onCancel;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final textTheme = Theme.of(context).textTheme;
    final instruction = verificationUri.isEmpty
        ? 'Open the verification page on a signed-in phone or computer and enter this code.'
        : 'On a signed-in phone or computer, open $verificationUri and enter this code.';
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.all(18),
      decoration: BoxDecoration(
        color: scheme.surfaceContainerLow,
        borderRadius: BorderRadius.circular(20),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(
                Icons.verified_user_outlined,
                size: 18,
                color: scheme.primary,
              ),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  'Approve this sign-in',
                  style: textTheme.titleMedium,
                ),
              ),
            ],
          ),
          const SizedBox(height: 8),
          Text(
            instruction,
            style: textTheme.bodySmall?.copyWith(
              color: scheme.onSurfaceVariant,
              height: 1.45,
            ),
          ),
          if (userCode.isNotEmpty) ...[
            const SizedBox(height: 14),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
              decoration: BoxDecoration(
                color: scheme.surface,
                borderRadius: BorderRadius.circular(14),
                border: Border.all(color: scheme.outlineVariant),
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    'Sign-in code',
                    style: textTheme.labelSmall?.copyWith(
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                  const SizedBox(height: 4),
                  SelectableText(
                    formatPairingCode(userCode),
                    style: textTheme.titleLarge?.copyWith(
                      fontFamily: 'monospace',
                      fontSize: 28,
                      letterSpacing: 4.0,
                      fontWeight: FontWeight.w700,
                      color: scheme.onSurface,
                    ),
                  ),
                ],
              ),
            ),
          ],
          const SizedBox(height: 14),
          Wrap(
            spacing: 10,
            runSpacing: 8,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              OutlinedButton.icon(
                onPressed: busy ? null : onOpenBrowser,
                icon: openingBrowser
                    ? const SizedBox(
                        width: 16,
                        height: 16,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.open_in_browser_outlined, size: 18),
                label: const Text('Open browser'),
              ),
              OutlinedButton.icon(
                onPressed: busy || userCode.isEmpty ? null : onCopyCode,
                icon: const Icon(Icons.copy_outlined, size: 18),
                label: const Text('Copy code'),
              ),
              TextButton(
                onPressed: busy ? null : onCancel,
                style: TextButton.styleFrom(
                  minimumSize: const Size(0, 48),
                  padding: const EdgeInsets.symmetric(horizontal: 16),
                ),
                child: const Text('Cancel'),
              ),
            ],
          ),
        ],
      ),
    );
  }
}
