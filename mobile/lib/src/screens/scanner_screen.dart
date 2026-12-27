import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

import '../api/api_exception.dart';
import '../api/models.dart';
import '../providers.dart';
import '../scanner/barcode.dart';
import '../scanner/cover_ocr.dart';
import '../scanner/label_pdf.dart';
import '../scanner/qr_payload.dart';
import '../scanner/title_matcher.dart';
import '../widgets/common.dart';
import 'game_detail_screen.dart';
import 'qr_labels_screen.dart';

enum ScannerMode { lookup, shelve }

typedef ScannerCodeCallback = void Function(String raw, {required bool isQr});

/// Renders the camera pane. Tests inject a fake to feed codes without touching
/// the camera plugin.
typedef ScannerCameraBuilder = Widget Function(
  BuildContext context, {
  required ScannerCodeCallback onCode,
  required bool paused,
});

class ScannerScreen extends ConsumerStatefulWidget {
  const ScannerScreen({super.key, this.coverTitleReader, this.cameraBuilder});

  final CoverTitleReader? coverTitleReader;
  final ScannerCameraBuilder? cameraBuilder;

  @override
  ConsumerState<ScannerScreen> createState() => _ScannerScreenState();
}

sealed class _LookupState {
  const _LookupState();
}

class _LookupIdle extends _LookupState {
  const _LookupIdle();
}

class _LookupLoading extends _LookupState {
  const _LookupLoading(this.message);
  final String message;
}

class _LookupGame extends _LookupState {
  const _LookupGame({
    required this.game,
    required this.location,
    required this.barcode,
  });

  final Game game;
  final String location;
  final String barcode;
}

class _LookupLocation extends _LookupState {
  const _LookupLocation({required this.location, required this.games});

  final String location;
  final List<Game> games;
}

class _LookupUnknownBarcode extends _LookupState {
  const _LookupUnknownBarcode(this.barcode);
  final String barcode;
}

class _LookupNotFound extends _LookupState {
  const _LookupNotFound(this.gameId);
  final int gameId;
}

class _LookupError extends _LookupState {
  const _LookupError(this.message, {this.onRetry, this.code});

  final String message;
  final VoidCallback? onRetry;
  final String? code;
}

class _ScannerScreenState extends ConsumerState<ScannerScreen> {
  late final CoverTitleReader _coverReader;
  final _shelveLocation = TextEditingController();

  ScannerMode _mode = ScannerMode.lookup;
  bool _handling = false;
  bool _routeCovered = false;
  String? _lastCode;
  String? _cameraNotice;

  _LookupState _lookup = const _LookupIdle();
  bool _lookupSearchOpen = false;
  int _lookupToken = 0;

  bool _ocrBusy = false;
  String? _ocrError;
  String? _ocrText;
  List<GameTitleMatch>? _ocrMatches;
  bool _ocrCanRetryMatch = false;
  int _ocrToken = 0;

  Game? _shelveGame;
  String _shelveGameCurrentLocation = '';
  bool _shelveLocationPreset = false;
  bool _shelveLoading = false;
  String _shelveLoadingMessage = '';
  bool _shelveBusy = false;
  String? _shelveError;
  VoidCallback? _shelveRetry;
  String? _shelveBarcode;
  bool _shelveSearchOpen = false;
  int _shelveToken = 0;

  @override
  void initState() {
    super.initState();
    _coverReader = widget.coverTitleReader ?? MlKitCoverTitleReader();
  }

  @override
  void dispose() {
    _shelveLocation.dispose();
    super.dispose();
  }

  String _detailLocation(GameDetail detail) {
    final shelf = detail.location.trim();
    return shelf.isNotEmpty ? shelf : detail.game.location.trim();
  }

  String _friendlyError(Object error, String fallback) {
    if (error is ApiException) {
      final message = error.message.trim();
      if (message.isNotEmpty) return message;
    }
    return fallback;
  }

  void _clearOcr() {
    _ocrToken++;
    _ocrBusy = false;
    _ocrError = null;
    _ocrText = null;
    _ocrMatches = null;
    _ocrCanRetryMatch = false;
  }

  bool get _cameraPaused {
    if (_routeCovered) return true;
    if (_mode == ScannerMode.lookup) {
      return _lookup is! _LookupIdle ||
          _lookupSearchOpen ||
          _ocrBusy ||
          _ocrError != null ||
          _ocrMatches != null;
    }
    return _handling ||
        _shelveLoading ||
        _shelveBusy ||
        _ocrBusy ||
        _ocrError != null ||
        _ocrMatches != null ||
        (_shelveGame == null && (_shelveSearchOpen || _shelveBarcode != null));
  }

  VoidCallback? get _fallbackSearchAction {
    if (_mode == ScannerMode.lookup) return _openSearch;
    if (_shelveGame == null) return _openSearch;
    return null;
  }

  void _resetFlowState({String? prefillLocation}) {
    _lookupToken++;
    _shelveToken++;
    _clearOcr();
    _handling = false;
    _lastCode = null;
    _cameraNotice = null;
    _lookup = const _LookupIdle();
    _lookupSearchOpen = false;
    _shelveGame = null;
    _shelveGameCurrentLocation = '';
    _shelveLocation.clear();
    _shelveLocationPreset = prefillLocation != null;
    if (prefillLocation != null) _shelveLocation.text = prefillLocation;
    _shelveLoading = false;
    _shelveLoadingMessage = '';
    _shelveBusy = false;
    _shelveError = null;
    _shelveRetry = null;
    _shelveBarcode = null;
    _shelveSearchOpen = false;
  }

  void _setMode(ScannerMode mode) {
    if (mode == _mode) return;
    setState(() {
      _mode = mode;
      _resetFlowState();
    });
  }

  void _scanAnother() {
    setState(() {
      _lookupToken++;
      _clearOcr();
      _handling = false;
      _lastCode = null;
      _cameraNotice = null;
      _lookup = const _LookupIdle();
      _lookupSearchOpen = false;
    });
  }

  void _shelveScanAnother() {
    setState(() {
      _shelveToken++;
      _clearOcr();
      _handling = false;
      _lastCode = null;
      _cameraNotice = null;
      _shelveGame = null;
      _shelveGameCurrentLocation = '';
      _shelveLocation.clear();
      _shelveLocationPreset = false;
      _shelveLoading = false;
      _shelveLoadingMessage = '';
      _shelveBusy = false;
      _shelveError = null;
      _shelveRetry = null;
      _shelveBarcode = null;
      _shelveSearchOpen = false;
    });
  }

  void _resetOcr() {
    setState(() {
      _clearOcr();
      _cameraNotice = null;
      _lastCode = null;
    });
  }

  void _shelveFromLocation(String location) {
    setState(() {
      _mode = ScannerMode.shelve;
      _resetFlowState(prefillLocation: location);
      _cameraNotice =
          'Location set to “$location”. Identify the game to shelve next.';
    });
  }

  Future<void> _openQrLabels() async {
    setState(() => _routeCovered = true);
    try {
      await Navigator.of(
        context,
      ).push<void>(MaterialPageRoute(builder: (_) => const QrLabelsScreen()));
    } finally {
      if (mounted) setState(() => _routeCovered = false);
    }
  }

  void _onCode(String raw, {required bool isQr}) {
    final cleaned = raw.trim();
    if (cleaned.isEmpty || _handling || _cameraPaused) return;
    if (_lastCode == cleaned) return;
    _lastCode = cleaned;

    if (isQr) {
      final payload = parseShelfQr(cleaned);
      if (payload == null) {
        setState(() {
          _cameraNotice = 'That QR code isn’t a Shelf label. Print labels from QR labels and try again.';
        });
        return;
      }
      setState(() {
        _cameraNotice = null;
        if (_mode == ScannerMode.lookup) {
          _lookupSearchOpen = false;
        } else {
          _shelveSearchOpen = false;
        }
        _clearOcr();
      });
      switch (payload) {
        case GameQrPayload(:final gameId):
          _handleGameQr(gameId);
        case LocationQrPayload(:final location):
          _handleLocationQr(location);
      }
      return;
    }

    final barcode = normaliseBarcode(cleaned);
    if (barcode.isEmpty) return;
    setState(() {
      _cameraNotice = null;
      if (_mode == ScannerMode.lookup) {
        _lookupSearchOpen = false;
      } else {
        _shelveSearchOpen = false;
      }
      _clearOcr();
    });
    if (_mode == ScannerMode.lookup) {
      unawaited(_lookupBarcode(barcode));
    } else {
      unawaited(_shelveBarcodeScan(barcode));
    }
  }

  void _handleGameQr(int gameId) {
    if (_mode == ScannerMode.lookup) {
      unawaited(_lookupGameById(gameId));
      return;
    }
    if (_shelveGame != null) {
      setState(() {
        _cameraNotice = 'You’re choosing a location. Scan a location label or pick one below.';
      });
      return;
    }
    unawaited(_identifyShelveGameById(gameId));
  }

  void _handleLocationQr(String location) {
    if (_mode == ScannerMode.lookup) {
      unawaited(_lookupLocation(location));
      return;
    }
    final trimmed = location.trim();
    if (_shelveGame != null && _shelveLocation.text.trim() == trimmed) return;
    setState(() {
      _shelveLocation.text = trimmed;
      _shelveError = null;
      _shelveRetry = null;
      if (_shelveGame == null) {
        _shelveLocationPreset = true;
        _cameraNotice =
            'Location set to “$trimmed”. Now identify the game to shelve.';
      } else {
        _cameraNotice = 'Location set to “$trimmed”. Tap Shelve game to save.';
      }
    });
  }

  void _showLookupGame(Game game, {String? location, String? barcode}) {
    setState(() {
      _lookupToken++;
      _clearOcr();
      _lookupSearchOpen = false;
      _handling = false;
      _cameraNotice = null;
      _lookup = _LookupGame(
        game: game,
        location: (location ?? game.location).trim(),
        barcode: (barcode ?? game.barcode).trim(),
      );
    });
  }

  Future<void> _lookupGameById(int id) async {
    final token = ++_lookupToken;
    setState(() {
      _lookupSearchOpen = false;
      _clearOcr();
      _cameraNotice = null;
      _handling = true;
      _lookup = _LookupLoading('Looking up game #$id…');
    });
    try {
      final detail = await ref.read(apiClientProvider).game(id);
      if (!mounted || token != _lookupToken) return;
      _showLookupGame(
        detail.game,
        location: _detailLocation(detail),
        barcode: detail.barcode.trim().isNotEmpty
            ? detail.barcode
            : detail.game.barcode,
      );
    } on ApiException catch (error) {
      if (!mounted || token != _lookupToken) return;
      setState(() {
        _handling = false;
        _lookup = error.statusCode == 404
            ? _LookupNotFound(id)
            : _LookupError(
                _friendlyError(
                  error,
                  'Could not look up that label. Try again.',
                ),
                onRetry: () => _lookupGameById(id),
              );
      });
    } catch (_) {
      if (!mounted || token != _lookupToken) return;
      setState(() {
        _handling = false;
        _lookup = _LookupError(
          'Could not look up that label. Check your connection and try again.',
          onRetry: () => _lookupGameById(id),
        );
      });
    }
  }

  Future<void> _lookupBarcode(String barcode) async {
    final token = ++_lookupToken;
    setState(() {
      _lookupSearchOpen = false;
      _clearOcr();
      _cameraNotice = null;
      _handling = true;
      _lookup = _LookupLoading('Looking up barcode $barcode…');
    });
    try {
      final page = await ref
          .read(apiClientProvider)
          .games(barcode: barcode, limit: 10);
      if (!mounted || token != _lookupToken) return;
      if (page.items.isEmpty) {
        setState(() {
          _handling = false;
          _lookup = _LookupUnknownBarcode(barcode);
        });
        return;
      }
      final game = page.items.first;
      _showLookupGame(
        game,
        location: game.location,
        barcode: game.barcode.trim().isNotEmpty ? game.barcode : barcode,
      );
    } on ApiException catch (error) {
      if (!mounted || token != _lookupToken) return;
      setState(() {
        _handling = false;
        _lookup = _LookupError(
          _friendlyError(error, 'Could not look up that barcode. Try again.'),
          onRetry: () => _lookupBarcode(barcode),
          code: barcode,
        );
      });
    } catch (_) {
      if (!mounted || token != _lookupToken) return;
      setState(() {
        _handling = false;
        _lookup = _LookupError(
          'Could not look up that barcode. Check your connection and try again.',
          onRetry: () => _lookupBarcode(barcode),
          code: barcode,
        );
      });
    }
  }

  Future<void> _lookupLocation(String location) async {
    final token = ++_lookupToken;
    setState(() {
      _lookupSearchOpen = false;
      _clearOcr();
      _cameraNotice = null;
      _handling = true;
      _lookup = _LookupLoading('Checking $location…');
    });
    try {
      final games = await ref.read(ownedGamesProvider.future);
      if (!mounted || token != _lookupToken) return;
      final needle = location.trim().toLowerCase();
      final matches =
          games
              .where((game) => game.location.trim().toLowerCase() == needle)
              .toList()
            ..sort(
              (a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()),
            );
      setState(() {
        _handling = false;
        _lookup = _LookupLocation(location: location.trim(), games: matches);
      });
    } catch (error) {
      if (!mounted || token != _lookupToken) return;
      setState(() {
        _handling = false;
        _lookup = _LookupError(
          _friendlyError(
            error,
            'Could not load your shelf to check that location.',
          ),
          onRetry: () {
            ref.invalidate(ownedGamesProvider);
            unawaited(_lookupLocation(location));
          },
        );
      });
    }
  }

  void _applyShelveGame(Game game, {String? location, required int token}) {
    if (!mounted || token != _shelveToken) return;
    final current = (location ?? game.location).trim();
    setState(() {
      _handling = false;
      _shelveLoading = false;
      _shelveLoadingMessage = '';
      _shelveBusy = false;
      _shelveError = null;
      _shelveRetry = null;
      _shelveBarcode = null;
      _shelveSearchOpen = false;
      _cameraNotice = null;
      _clearOcr();
      _shelveGame = game;
      _shelveGameCurrentLocation = current;
      if (!_shelveLocationPreset) {
        _shelveLocation.text = current;
      }
      _shelveLocationPreset = false;
    });
  }

  Future<void> _identifyShelveGameById(int id) async {
    final token = ++_shelveToken;
    setState(() {
      _shelveSearchOpen = false;
      _shelveBarcode = null;
      _clearOcr();
      _cameraNotice = null;
      _handling = true;
      _shelveLoading = true;
      _shelveLoadingMessage = 'Looking up game #$id…';
      _shelveError = null;
      _shelveRetry = null;
    });
    try {
      final detail = await ref.read(apiClientProvider).game(id);
      if (!mounted || token != _shelveToken) return;
      _applyShelveGame(
        detail.game,
        location: _detailLocation(detail),
        token: token,
      );
    } on ApiException catch (error) {
      if (!mounted || token != _shelveToken) return;
      setState(() {
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
        _shelveError = error.statusCode == 404
            ? 'That label points to game #$id, which isn’t on your shelf.'
            : _friendlyError(error, 'Could not look up that game. Try again.');
        _shelveRetry = error.statusCode == 404
            ? null
            : () => _identifyShelveGameById(id);
      });
    } catch (_) {
      if (!mounted || token != _shelveToken) return;
      setState(() {
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
        _shelveError =
            'Could not look up that game. Check your connection and try again.';
        _shelveRetry = () => _identifyShelveGameById(id);
      });
    }
  }

  Future<void> _shelveBarcodeScan(String barcode) async {
    if (_shelveGame != null) {
      setState(() {
        _cameraNotice = 'You’re choosing a location. Scan a location label or pick one below.';
      });
      return;
    }
    final token = ++_shelveToken;
    setState(() {
      _shelveSearchOpen = false;
      _shelveBarcode = null;
      _clearOcr();
      _cameraNotice = null;
      _handling = true;
      _shelveLoading = true;
      _shelveLoadingMessage = 'Looking up barcode $barcode…';
      _shelveError = null;
      _shelveRetry = null;
    });
    try {
      final page = await ref
          .read(apiClientProvider)
          .games(barcode: barcode, limit: 10);
      if (!mounted || token != _shelveToken) return;
      if (page.items.isEmpty) {
        setState(() {
          _handling = false;
          _shelveLoading = false;
          _shelveLoadingMessage = '';
          _shelveBarcode = barcode;
        });
        return;
      }
      final game = page.items.first;
      _applyShelveGame(game, location: game.location, token: token);
    } on ApiException catch (error) {
      if (!mounted || token != _shelveToken) return;
      setState(() {
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
        _shelveError = _friendlyError(
          error,
          'Could not look up that barcode. Try again.',
        );
        _shelveRetry = () => _shelveBarcodeScan(barcode);
      });
    } catch (_) {
      if (!mounted || token != _shelveToken) return;
      setState(() {
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
        _shelveError = 'Could not look up that barcode. Check your connection and try again.';
        _shelveRetry = () => _shelveBarcodeScan(barcode);
      });
    }
  }

  Future<void> _saveShelve() async {
    final game = _shelveGame;
    if (game == null || _shelveBusy) return;
    final location = _shelveLocation.text.trim();
    if (location.isEmpty) {
      setState(() {
        _shelveError = 'Choose or type a location before shelving.';
      });
      return;
    }
    final token = ++_shelveToken;
    setState(() {
      _shelveBusy = true;
      _handling = true;
      _shelveError = null;
      _shelveRetry = null;
      _cameraNotice = null;
    });
    try {
      final detail = await ref.read(apiClientProvider).patchGame(game.id, {
        'location': location,
      });
      if (!mounted || token != _shelveToken) return;
      final savedLocation = _detailLocation(detail);
      setState(() {
        _handling = false;
        _shelveBusy = false;
        _shelveGame = null;
        _shelveGameCurrentLocation = '';
        _shelveLocation.clear();
        _shelveLocationPreset = false;
        _shelveError = null;
        _shelveRetry = null;
        _shelveBarcode = null;
        _shelveSearchOpen = false;
        _cameraNotice = null;
        _lastCode = null;
      });
      ref.invalidate(ownedGamesProvider);
      ref.invalidate(gamesProvider);
      ref.invalidate(gameProvider(game.id));
      ref.invalidate(statsProvider(DateTime.now().year));
      if (mounted) {
        showShelfSnack(
          context,
          'Shelved ${game.name} in '
          '${savedLocation.isEmpty ? location : savedLocation}.',
        );
      }
    } catch (error) {
      if (!mounted || token != _shelveToken) return;
      setState(() {
        _handling = false;
        _shelveBusy = false;
        _shelveError = _friendlyError(
          error,
          'Could not save the location. Check your connection and try again.',
        );
        _shelveRetry = () => _saveShelve();
      });
    }
  }

  Future<void> _readCoverTitle() async {
    if (_ocrBusy) return;
    if (_mode == ScannerMode.shelve && _shelveGame != null) return;
    _clearOcr();
    final token = ++_ocrToken;
    setState(() {
      _ocrBusy = true;
      _ocrError = null;
      _ocrMatches = null;
      _ocrText = null;
      _ocrCanRetryMatch = false;
      _cameraNotice = null;
      if (_mode == ScannerMode.lookup) {
        _lookupToken++;
        _lookup = const _LookupIdle();
        _lookupSearchOpen = false;
        _handling = false;
      } else {
        _shelveToken++;
        _shelveSearchOpen = false;
        _shelveBarcode = null;
        _shelveError = null;
        _shelveRetry = null;
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
      }
    });
    String? text;
    try {
      text = await _coverReader.readTitleFromCamera();
    } catch (_) {
      text = null;
    }
    if (!mounted || token != _ocrToken) return;
    if (text == null || text.trim().isEmpty) {
      setState(() {
        _ocrBusy = false;
        _ocrError = 'No title could be read from that photo. Try again in good light, or search your collection.';
        _ocrCanRetryMatch = false;
      });
      return;
    }
    final captured = text.trim();
    setState(() {
      _ocrText = captured;
      _ocrBusy = true;
    });
    await _matchCoverText(captured, token);
  }

  Future<void> _matchCoverText(String text, int token) async {
    try {
      final games = await ref.read(ownedGamesProvider.future);
      if (!mounted || token != _ocrToken) return;
      final matches = matchGameTitle(text, games);
      setState(() {
        _ocrBusy = false;
        _ocrError = null;
        _ocrText = text;
        _ocrMatches = matches;
        _ocrCanRetryMatch = false;
      });
    } catch (_) {
      if (!mounted || token != _ocrToken) return;
      setState(() {
        _ocrBusy = false;
        _ocrError = 'Could not load your collection to match that title.';
        _ocrText = text;
        _ocrMatches = null;
        _ocrCanRetryMatch = true;
      });
    }
  }

  Future<void> _retryOcrMatch() async {
    final text = _ocrText;
    if (text == null) {
      await _readCoverTitle();
      return;
    }
    ref.invalidate(ownedGamesProvider);
    final token = ++_ocrToken;
    setState(() {
      _ocrBusy = true;
      _ocrError = null;
      _ocrMatches = null;
      _ocrCanRetryMatch = false;
    });
    await _matchCoverText(text, token);
  }

  void _selectCoverMatch(Game game) {
    if (_mode == ScannerMode.shelve) {
      if (_shelveGame != null) return;
      final token = ++_shelveToken;
      _applyShelveGame(game, location: game.location, token: token);
      return;
    }
    _showLookupGame(game, location: game.location);
  }

  void _openSearch() {
    setState(() {
      _cameraNotice = null;
      _clearOcr();
      if (_mode == ScannerMode.lookup) {
        _lookupToken++;
        _lookup = const _LookupIdle();
        _lookupSearchOpen = true;
        _handling = false;
      } else if (_shelveGame == null) {
        _shelveToken++;
        _shelveBarcode = null;
        _shelveError = null;
        _shelveRetry = null;
        _shelveSearchOpen = true;
        _handling = false;
        _shelveLoading = false;
        _shelveLoadingMessage = '';
      }
    });
  }

  void _onSearchSelected(Game game) {
    if (_mode == ScannerMode.shelve) {
      if (_shelveGame != null) return;
      final token = ++_shelveToken;
      _applyShelveGame(game, location: game.location, token: token);
      return;
    }
    _showLookupGame(game, location: game.location);
  }

  void _onBarcodeLinked(GameDetail detail) {
    if (!mounted) return;
    final location = _detailLocation(detail);
    final barcode = detail.barcode.trim().isNotEmpty
        ? detail.barcode.trim()
        : detail.game.barcode.trim();
    if (_mode == ScannerMode.shelve) {
      if (_shelveGame != null) return;
      final token = ++_shelveToken;
      _applyShelveGame(detail.game, location: location, token: token);
    } else {
      setState(() {
        _lookupToken++;
        _handling = false;
        _cameraNotice = null;
        _lookup = _LookupGame(
          game: detail.game,
          location: location,
          barcode: barcode,
        );
      });
    }
    ref.invalidate(ownedGamesProvider);
    ref.invalidate(gamesProvider);
    ref.invalidate(gameProvider(detail.game.id));
    ref.invalidate(statsProvider(DateTime.now().year));
    showShelfSnack(context, 'Barcode linked to ${detail.game.name}.');
  }

  Future<void> _openGame(Game game) async {
    await Navigator.of(context).push<void>(
      MaterialPageRoute(
        builder: (_) => GameDetailScreen(gameId: game.id, initial: game),
      ),
    );
    if (!mounted) return;
    ref.invalidate(ownedGamesProvider);
    if (_mode != ScannerMode.lookup) return;
    final current = _lookup;
    if (current is! _LookupGame || current.game.id != game.id) return;
    try {
      final detail = await ref.read(apiClientProvider).game(game.id);
      if (!mounted) return;
      final latest = _lookup;
      if (latest is _LookupGame && latest.game.id == game.id) {
        setState(() {
          _lookup = _LookupGame(
            game: detail.game,
            location: _detailLocation(detail),
            barcode: detail.barcode.trim().isNotEmpty
                ? detail.barcode
                : latest.barcode,
          );
        });
      }
    } catch (_) {
      // Keep the existing result if the quiet refresh fails.
    }
  }

  Future<void> _editLookupLocation(_LookupGame state) async {
    final updated = await showModalBottomSheet<String>(
      context: context,
      isScrollControlled: true,
      backgroundColor: Theme.of(context).colorScheme.surface,
      builder: (_) => _LocationEditSheet(
        gameId: state.game.id,
        gameName: state.game.name,
        initialLocation: state.location,
      ),
    );
    if (updated == null || !mounted) return;
    final trimmed = updated.trim();
    ref.invalidate(ownedGamesProvider);
    ref.invalidate(gamesProvider);
    ref.invalidate(gameProvider(state.game.id));
    ref.invalidate(statsProvider(DateTime.now().year));
    setState(() {
      final current = _lookup;
      if (current is _LookupGame && current.game.id == state.game.id) {
        _lookup = _LookupGame(
          game: state.game,
          location: trimmed,
          barcode: state.barcode,
        );
      }
    });
    if (!mounted) return;
    showShelfSnack(
      context,
      trimmed.isEmpty ? 'Location cleared.' : 'Location updated.',
    );
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final ownedAsync = ref.watch(ownedGamesProvider);
    final ownedGames = ownedAsync.value ?? const <Game>[];
    return Scaffold(
      body: SafeArea(
        child: Column(
          children: [
            _TopBar(
              onBack: () => Navigator.of(context).maybePop(),
              onOpenLabels: _openQrLabels,
            ),
            Expanded(
              child: SingleChildScrollView(
                padding: const EdgeInsets.fromLTRB(20, 2, 20, 28),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    _ModeSelector(mode: _mode, onChanged: _setMode),
                    const SizedBox(height: 10),
                    Text(
                      _mode == ScannerMode.lookup
                          ? 'Scan a box barcode or a Shelf label to find a game and its home.'
                          : 'Identify a game, then scan or choose the shelf where it lives.',
                      style: Theme.of(context).textTheme.bodySmall?.copyWith(
                        color: scheme.onSurfaceVariant,
                        height: 1.4,
                      ),
                    ),
                    if (_mode == ScannerMode.shelve) ...[
                      const SizedBox(height: 12),
                      _ShelveSteps(step: _shelveGame == null ? 1 : 2),
                    ],
                    const SizedBox(height: 14),
                    _buildCamera(context),
                    if (_mode == ScannerMode.lookup || _shelveGame == null) ...[
                      const SizedBox(height: 10),
                      _ActionRow(
                        busy: _ocrBusy,
                        onReadCover: _ocrBusy ? null : _readCoverTitle,
                        onSearch: _openSearch,
                      ),
                    ],
                    if (_cameraNotice != null) ...[
                      const SizedBox(height: 10),
                      _NoticeBar(
                        message: _cameraNotice!,
                        onDismiss: () => setState(() => _cameraNotice = null),
                      ),
                    ],
                    if (_mode == ScannerMode.lookup)
                      _buildLookupContent(context)
                    else
                      _buildShelveContent(context, ownedGames),
                  ],
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildCamera(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final child = widget.cameraBuilder != null
        ? widget.cameraBuilder!(context, onCode: _onCode, paused: _cameraPaused)
        : _LiveScannerPane(
            paused: _cameraPaused,
            onCode: _onCode,
            onOpenSearch: _fallbackSearchAction,
            onOpenLabels: _openQrLabels,
          );
    return Container(
      height: 240,
      width: double.infinity,
      clipBehavior: Clip.antiAlias,
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHigh,
        borderRadius: BorderRadius.circular(20),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: child,
    );
  }

  Widget _buildLookupContent(BuildContext context) {
    if (_ocrBusy || _ocrError != null || _ocrMatches != null) {
      return Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _buildOcrPanel(),
      );
    }
    if (_lookupSearchOpen) {
      return Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _ScannerCard(
          eyebrow: 'Search your shelf',
          child: _CollectionSearchPanel(
            hintText: 'Search owned games…',
            onSelected: _onSearchSelected,
          ),
        ),
      );
    }
    final state = _lookup;
    return switch (state) {
      _LookupIdle() => const SizedBox.shrink(),
      _LookupLoading(:final message) => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _LoadingPanel(message: message),
      ),
      final _LookupGame gameState => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _GameResultCard(
          state: gameState,
          onOpen: () => _openGame(gameState.game),
          onEditLocation: () => _editLookupLocation(gameState),
          onScanAnother: _scanAnother,
        ),
      ),
      _LookupLocation(:final location, :final games) => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _LocationResultCard(
          location: location,
          games: games,
          onOpenGame: (game) => _openGame(game),
          onShelveHere: () => _shelveFromLocation(location),
          onScanAnother: _scanAnother,
        ),
      ),
      _LookupUnknownBarcode(:final barcode) => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _BarcodeLinkPanel(barcode: barcode, onLinked: _onBarcodeLinked),
      ),
      _LookupNotFound(:final gameId) => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: EmptyState(
          title: 'No game on that label',
          message:
              'This label points to game #$gameId, which isn’t on your shelf. '
              'It may have been removed or replaced after a re-sync.',
          icon: Icons.qr_code_2,
          actionLabel: 'Scan another',
          onAction: _scanAnother,
        ),
      ),
      _LookupError(:final message, :final onRetry, :final code) => Padding(
        padding: const EdgeInsets.only(top: 12),
        child: _ScannerCard(
          eyebrow: 'Lookup failed',
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              if (code != null) ...[
                _CodePill(text: code),
                const SizedBox(height: 10),
              ],
              _InlineError(message: message, onRetry: onRetry),
              const SizedBox(height: 6),
              TextButton.icon(
                onPressed: _scanAnother,
                icon: const Icon(Icons.qr_code_scanner, size: 18),
                label: const Text('Scan another'),
              ),
            ],
          ),
        ),
      ),
    };
  }

  Widget _buildOcrPanel() {
    if (_ocrBusy) {
      return const _LoadingPanel(message: 'Reading the cover…');
    }
    if (_ocrError != null) {
      return _ScannerCard(
        eyebrow: 'Cover title',
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            _InlineError(message: _ocrError!),
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 4,
              children: [
                if (_ocrCanRetryMatch)
                  FilledButton.icon(
                    onPressed: _retryOcrMatch,
                    style: FilledButton.styleFrom(
                      minimumSize: const Size(0, 42),
                      padding: const EdgeInsets.symmetric(horizontal: 14),
                    ),
                    icon: const Icon(Icons.refresh, size: 18),
                    label: const Text('Try matching again'),
                  )
                else
                  FilledButton.icon(
                    onPressed: _readCoverTitle,
                    style: FilledButton.styleFrom(
                      minimumSize: const Size(0, 42),
                      padding: const EdgeInsets.symmetric(horizontal: 14),
                    ),
                    icon: const Icon(Icons.photo_camera_outlined, size: 18),
                    label: const Text('Try again'),
                  ),
                OutlinedButton.icon(
                  onPressed: _openSearch,
                  style: OutlinedButton.styleFrom(
                    minimumSize: const Size(0, 42),
                    padding: const EdgeInsets.symmetric(horizontal: 12),
                  ),
                  icon: const Icon(Icons.search, size: 18),
                  label: const Text('Search collection'),
                ),
                TextButton(onPressed: _resetOcr, child: const Text('Dismiss')),
              ],
            ),
          ],
        ),
      );
    }
    final matches = _ocrMatches ?? const <GameTitleMatch>[];
    return _CoverMatchPanel(
      text: _ocrText ?? '',
      matches: matches,
      onSelect: _selectCoverMatch,
      onSearch: _openSearch,
      onRetryPhoto: _readCoverTitle,
      onDismiss: _resetOcr,
    );
  }

  Widget _buildShelveContent(BuildContext context, List<Game> ownedGames) {
    if (_shelveGame == null) {
      final hasPanel =
          _shelveLoading ||
          _shelveError != null ||
          _ocrBusy ||
          _ocrError != null ||
          _ocrMatches != null ||
          _shelveSearchOpen ||
          _shelveBarcode != null;
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (_shelveLoading)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: _LoadingPanel(message: _shelveLoadingMessage),
            ),
          if (_shelveError != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: _ScannerCard(
                eyebrow: 'Step 1 · Identify game',
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    _InlineError(message: _shelveError!, onRetry: _shelveRetry),
                    const SizedBox(height: 6),
                    TextButton.icon(
                      onPressed: _shelveScanAnother,
                      icon: const Icon(Icons.qr_code_scanner, size: 18),
                      label: const Text('Start again'),
                    ),
                  ],
                ),
              ),
            ),
          if (_ocrBusy || _ocrError != null || _ocrMatches != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: _buildOcrPanel(),
            ),
          if (_shelveSearchOpen)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: _ScannerCard(
                eyebrow: 'Step 1 · Search your shelf',
                child: _CollectionSearchPanel(
                  hintText: 'Search owned games…',
                  onSelected: _onSearchSelected,
                ),
              ),
            ),
          if (_shelveBarcode != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: _BarcodeLinkPanel(
                barcode: _shelveBarcode!,
                onLinked: _onBarcodeLinked,
              ),
            ),
          if (!hasPanel)
            const Padding(
              padding: EdgeInsets.only(top: 12),
              child: _ScannerCard(
                eyebrow: 'Step 1 · Identify game',
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      'Which game are you shelving?',
                      style: TextStyle(
                        fontFamily: 'Newsreader',
                        fontSize: 19,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    SizedBox(height: 6),
                    Text(
                      'Scan the box barcode or a game QR label above, read the '
                      'cover title, or search your shelf.',
                    ),
                  ],
                ),
              ),
            ),
        ],
      );
    }

    final game = _shelveGame!;
    final locations = distinctLocations(ownedGames);
    final currentLocation = _shelveGameCurrentLocation;
    final typedLocation = _shelveLocation.text.trim();
    final canSave = !_shelveBusy && typedLocation.isNotEmpty;
    return Padding(
      padding: const EdgeInsets.only(top: 12),
      child: _ScannerCard(
        eyebrow: 'Step 2 · Choose a location',
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                SizedBox(
                  width: 72,
                  child: GameCover(
                    imageUrl: game.imageUrl,
                    name: game.name,
                    radius: 10,
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        game.name,
                        style: Theme.of(context).textTheme.headlineSmall,
                      ),
                      const SizedBox(height: 6),
                      Row(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Icon(
                            Icons.place_outlined,
                            size: 15,
                            color: Theme.of(context)
                                .colorScheme
                                .onSurfaceVariant,
                          ),
                          const SizedBox(width: 6),
                          Expanded(
                            child: Text(
                              currentLocation.isEmpty
                                  ? 'Currently no location'
                                  : 'Currently $currentLocation',
                              style: Theme.of(context).textTheme.bodySmall
                                  ?.copyWith(
                                    color: Theme.of(context)
                                        .colorScheme
                                        .onSurfaceVariant,
                                  ),
                            ),
                          ),
                        ],
                      ),
                    ],
                  ),
                ),
              ],
            ),
            const SizedBox(height: 6),
            Align(
              alignment: Alignment.centerLeft,
              child: TextButton.icon(
                onPressed: _shelveBusy ? null : _shelveScanAnother,
                style: TextButton.styleFrom(
                  visualDensity: VisualDensity.compact,
                  padding: const EdgeInsets.symmetric(horizontal: 4),
                ),
                icon: const Icon(Icons.swap_horiz, size: 17),
                label: const Text('Choose another game'),
              ),
            ),
            const SizedBox(height: 10),
            Text(
              'Where should this game live? Scan a location label above, pick '
              'an existing shelf, or type a new one.',
              style: Theme.of(context).textTheme.bodySmall?.copyWith(
                color: Theme.of(context).colorScheme.onSurfaceVariant,
                height: 1.4,
              ),
            ),
            const SizedBox(height: 12),
            TextField(
              controller: _shelveLocation,
              enabled: !_shelveBusy,
              textInputAction: TextInputAction.done,
              textCapitalization: TextCapitalization.words,
              onChanged: (_) => setState(() {}),
              onSubmitted: (_) => _saveShelve(),
              decoration: const InputDecoration(
                labelText: 'Location',
                hintText: 'Living room, game cupboard…',
                prefixIcon: Icon(Icons.place_outlined),
              ),
            ),
            const SizedBox(height: 12),
            if (locations.isNotEmpty) ...[
              const Eyebrow('Existing locations'),
              const SizedBox(height: 8),
              Wrap(
                spacing: 6,
                runSpacing: 6,
                children: [
                  for (final location in locations)
                    ChoiceChip(
                      label: Text(location),
                      selected:
                          typedLocation.toLowerCase() == location.toLowerCase(),
                      onSelected: _shelveBusy
                          ? null
                          : (_) {
                              setState(() {
                                _shelveLocation.text = location;
                                _shelveLocation.selection =
                                    TextSelection.collapsed(
                                      offset: location.length,
                                    );
                                _shelveError = null;
                                _shelveRetry = null;
                              });
                            },
                    ),
                ],
              ),
              const SizedBox(height: 12),
            ],
            if (_shelveError != null) ...[
              _InlineError(message: _shelveError!, onRetry: _shelveRetry),
              const SizedBox(height: 12),
            ],
            SizedBox(
              width: double.infinity,
              child: FilledButton.icon(
                onPressed: canSave ? _saveShelve : null,
                icon: _shelveBusy
                    ? const SizedBox(
                        width: 16,
                        height: 16,
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : const Icon(Icons.inventory_2_outlined, size: 18),
                label: Text(_shelveBusy ? 'Saving…' : 'Shelve game'),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Camera pane and fallback
// ---------------------------------------------------------------------------

class _LiveScannerPane extends StatefulWidget {
  const _LiveScannerPane({
    required this.paused,
    required this.onCode,
    required this.onOpenSearch,
    required this.onOpenLabels,
  });

  final bool paused;
  final ScannerCodeCallback onCode;
  final VoidCallback? onOpenSearch;
  final VoidCallback onOpenLabels;

  @override
  State<_LiveScannerPane> createState() => _LiveScannerPaneState();
}

class _LiveScannerPaneState extends State<_LiveScannerPane>
    with WidgetsBindingObserver {
  late final MobileScannerController _controller;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _controller = MobileScannerController(
      formats: const [
        BarcodeFormat.qrCode,
        BarcodeFormat.microQrCode,
        BarcodeFormat.ean13,
        BarcodeFormat.ean8,
        BarcodeFormat.upcA,
        BarcodeFormat.upcE,
      ],
    );
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    unawaited(_controller.dispose());
    super.dispose();
  }

  @override
  void didUpdateWidget(covariant _LiveScannerPane oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.paused == oldWidget.paused) return;
    if (widget.paused) {
      unawaited(_pause());
    } else {
      unawaited(_startOrResume());
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.resumed:
        if (!widget.paused) unawaited(_startOrResume());
      case AppLifecycleState.inactive:
      case AppLifecycleState.hidden:
      case AppLifecycleState.paused:
        unawaited(_pause());
      case AppLifecycleState.detached:
        break;
    }
  }

  Future<void> _pause() async {
    try {
      await _controller.pause();
    } catch (_) {
      // The scanner shows its own error panel.
    }
  }

  Future<void> _startOrResume() async {
    try {
      final state = _controller.value;
      if (!state.isRunning && !state.isStarting) {
        await _controller.start();
      }
    } on MobileScannerException {
      // MobileScanner.errorBuilder surfaces the failure and offers retry.
    } catch (_) {
      // Ignore; the pane falls back to the error panel.
    }
  }

  Future<void> _toggleTorch() async {
    try {
      await _controller.toggleTorch();
    } catch (_) {
      if (mounted) {
        showShelfSnack(context, 'Flashlight unavailable.', error: true);
      }
    }
  }

  void _onDetect(BarcodeCapture capture) {
    for (final barcode in capture.barcodes) {
      final raw = barcode.rawValue;
      if (raw == null || raw.trim().isEmpty) continue;
      final isQr =
          barcode.format == BarcodeFormat.qrCode ||
          barcode.format == BarcodeFormat.microQrCode;
      widget.onCode(raw, isQr: isQr);
      break;
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Semantics(
      label: 'Camera scanner preview',
      container: true,
      child: ValueListenableBuilder<MobileScannerState>(
        valueListenable: _controller,
        builder: (context, state, _) {
          final showOverlay =
              state.error == null && (state.isRunning || widget.paused);
          return Stack(
            fit: StackFit.expand,
            children: [
              MobileScanner(
                controller: _controller,
                useAppLifecycleState: false,
                onDetect: _onDetect,
                placeholderBuilder: (context) => ColoredBox(
                  color: scheme.inverseSurface,
                  child: Center(
                    child: CircularProgressIndicator(
                      strokeWidth: 2,
                      color: scheme.onInverseSurface,
                    ),
                  ),
                ),
                errorBuilder: (context, error) => _CameraFallbackPanel(
                  error: error,
                  onRetry: _startOrResume,
                  onOpenSearch: widget.onOpenSearch,
                  onOpenLabels: widget.onOpenLabels,
                ),
              ),
              if (showOverlay)
                IgnorePointer(
                  child: Stack(
                    fit: StackFit.expand,
                    children: [
                      Center(
                        child: Container(
                          width: 220,
                          height: 132,
                          decoration: BoxDecoration(
                            borderRadius: BorderRadius.circular(16),
                            border: Border.all(
                              color: Colors.white.withValues(alpha: .86),
                              width: 2,
                            ),
                            boxShadow: [
                              BoxShadow(
                                color: Colors.black.withValues(alpha: .3),
                                blurRadius: 6,
                              ),
                            ],
                          ),
                        ),
                      ),
                      Positioned(
                        left: 0,
                        right: 0,
                        bottom: 10,
                        child: Center(
                          child: Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 10,
                              vertical: 5,
                            ),
                            decoration: BoxDecoration(
                              color: Colors.black.withValues(alpha: .62),
                              borderRadius: BorderRadius.circular(999),
                            ),
                            child: Text(
                              widget.paused
                                  ? 'Camera paused'
                                  : 'Point at a barcode or Shelf label',
                              style: Theme.of(context).textTheme.labelSmall
                                  ?.copyWith(
                                    color: Colors.white,
                                    letterSpacing: .4,
                                    fontWeight: FontWeight.w600,
                                  ),
                            ),
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
              if (showOverlay &&
                  state.isRunning &&
                  state.torchState != TorchState.unavailable)
                Positioned(
                  top: 8,
                  right: 8,
                  child: IconButton.filledTonal(
                    onPressed: _toggleTorch,
                    tooltip: state.torchState == TorchState.on
                        ? 'Turn flashlight off'
                        : 'Turn flashlight on',
                    icon: Icon(
                      state.torchState == TorchState.on
                          ? Icons.flashlight_on
                          : Icons.flashlight_off,
                      size: 19,
                    ),
                  ),
                ),
            ],
          );
        },
      ),
    );
  }
}

class _CameraFallbackPanel extends StatelessWidget {
  const _CameraFallbackPanel({
    required this.error,
    required this.onRetry,
    required this.onOpenSearch,
    required this.onOpenLabels,
  });

  final MobileScannerException error;
  final VoidCallback onRetry;
  final VoidCallback? onOpenSearch;
  final VoidCallback onOpenLabels;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final denied = error.errorCode == MobileScannerErrorCode.permissionDenied;
    final unsupported = error.errorCode == MobileScannerErrorCode.unsupported;
    final title = denied
        ? 'Camera permission needed'
        : unsupported
        ? 'Camera unavailable'
        : 'Camera couldn’t start';
    final message = denied
        ? 'The Shelf only uses the camera while you scan. Allow camera access '
              'for The Shelf in Android Settings, or keep going below with '
              'search, cover photos and QR labels.'
        : unsupported
        ? 'This device has no camera the scanner can use. Search your shelf, '
              'read a cover photo, or print QR labels instead.'
        : 'The camera couldn’t start right now. Try again, or use search, '
              'cover photos and QR labels instead.';
    final compactButton = ButtonStyle(
      minimumSize: const WidgetStatePropertyAll(Size(0, 38)),
      padding: const WidgetStatePropertyAll(
        EdgeInsets.symmetric(horizontal: 12),
      ),
      visualDensity: VisualDensity.compact,
    );
    return ColoredBox(
      color: scheme.surface,
      child: Center(
        child: SingleChildScrollView(
          padding: const EdgeInsets.all(14),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Container(
                width: 38,
                height: 38,
                decoration: BoxDecoration(
                  color: scheme.primaryContainer,
                  shape: BoxShape.circle,
                ),
                child: Icon(
                  denied
                      ? Icons.no_photography_outlined
                      : Icons.camera_alt_outlined,
                  size: 20,
                  color: scheme.primary,
                ),
              ),
              const SizedBox(height: 8),
              Text(
                title,
                textAlign: TextAlign.center,
                style: Theme.of(context).textTheme.titleMedium,
              ),
              const SizedBox(height: 4),
              Text(
                message,
                textAlign: TextAlign.center,
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: scheme.onSurfaceVariant, height: 1.35),
              ),
              const SizedBox(height: 10),
              Wrap(
                alignment: WrapAlignment.center,
                spacing: 6,
                runSpacing: 6,
                children: [
                  FilledButton.icon(
                    onPressed: onRetry,
                    style: compactButton,
                    icon: const Icon(Icons.refresh, size: 16),
                    label: const Text('Try camera again'),
                  ),
                  if (onOpenSearch != null)
                    OutlinedButton.icon(
                      onPressed: onOpenSearch,
                      style: compactButton,
                      icon: const Icon(Icons.search, size: 16),
                      label: const Text('Search shelf'),
                    ),
                  OutlinedButton.icon(
                    onPressed: onOpenLabels,
                    style: compactButton,
                    icon: const Icon(Icons.qr_code_2, size: 16),
                    label: const Text('QR labels'),
                  ),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Scanner chrome
// ---------------------------------------------------------------------------

class _TopBar extends StatelessWidget {
  const _TopBar({required this.onBack, required this.onOpenLabels});

  final VoidCallback onBack;
  final VoidCallback onOpenLabels;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(8, 4, 8, 4),
      child: Row(
        children: [
          IconButton(
            onPressed: onBack,
            tooltip: 'Back',
            icon: const Icon(Icons.arrow_back),
          ),
          Text('Scanner', style: Theme.of(context).textTheme.headlineSmall),
          const Spacer(),
          TextButton.icon(
            onPressed: onOpenLabels,
            icon: const Icon(Icons.qr_code_2, size: 19),
            label: const Text('QR labels'),
          ),
        ],
      ),
    );
  }
}

class _ModeSelector extends StatelessWidget {
  const _ModeSelector({required this.mode, required this.onChanged});

  final ScannerMode mode;
  final ValueChanged<ScannerMode> onChanged;

  @override
  Widget build(BuildContext context) {
    return SegmentedButton<ScannerMode>(
      expandedInsets: EdgeInsets.zero,
      showSelectedIcon: false,
      segments: const [
        ButtonSegment(
          value: ScannerMode.lookup,
          icon: Icon(Icons.search),
          label: Text('Lookup'),
        ),
        ButtonSegment(
          value: ScannerMode.shelve,
          icon: Icon(Icons.inventory_2_outlined),
          label: Text('Shelve'),
        ),
      ],
      selected: {mode},
      onSelectionChanged: (value) => onChanged(value.first),
    );
  }
}

class _ShelveSteps extends StatelessWidget {
  const _ShelveSteps({required this.step});

  final int step;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Expanded(
          child: _StepPill(
            number: 1,
            label: 'Identify game',
            active: step == 1,
            done: step > 1,
          ),
        ),
        const SizedBox(width: 8),
        Expanded(
          child: _StepPill(
            number: 2,
            label: 'Choose location',
            active: step == 2,
            done: false,
          ),
        ),
      ],
    );
  }
}

class _StepPill extends StatelessWidget {
  const _StepPill({
    required this.number,
    required this.label,
    required this.active,
    required this.done,
  });

  final int number;
  final String label;
  final bool active;
  final bool done;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final highlighted = active || done;
    final status = active
        ? 'current step'
        : done
        ? 'completed'
        : 'upcoming';
    return Semantics(
      container: true,
      excludeSemantics: true,
      label: 'Step $number of 2: $label, $status',
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 8),
        decoration: BoxDecoration(
          color: active ? scheme.primaryContainer : scheme.surface,
          borderRadius: BorderRadius.circular(12),
          border: Border.all(
            color: active
                ? scheme.primary.withValues(alpha: .5)
                : scheme.outlineVariant,
          ),
        ),
        child: Row(
          children: [
            Container(
              width: 22,
              height: 22,
              alignment: Alignment.center,
              decoration: BoxDecoration(
                color: highlighted
                    ? scheme.primary
                    : scheme.surfaceContainerHigh,
                shape: BoxShape.circle,
              ),
              child: done
                  ? Icon(Icons.check, size: 14, color: scheme.onPrimary)
                  : Text(
                      '$number',
                      style: Theme.of(context).textTheme.labelSmall?.copyWith(
                        color: active
                            ? scheme.onPrimary
                            : scheme.onSurfaceVariant,
                        letterSpacing: 0,
                        fontWeight: FontWeight.w700,
                      ),
                    ),
            ),
            const SizedBox(width: 8),
            Expanded(
              child: Text(
                label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: Theme.of(context).textTheme.labelMedium?.copyWith(
                  color: active ? scheme.primary : scheme.onSurfaceVariant,
                  fontWeight: active ? FontWeight.w700 : FontWeight.w500,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _ActionRow extends StatelessWidget {
  const _ActionRow({
    required this.busy,
    required this.onReadCover,
    required this.onSearch,
  });

  final bool busy;
  final VoidCallback? onReadCover;
  final VoidCallback onSearch;

  @override
  Widget build(BuildContext context) {
    return Wrap(
      spacing: 8,
      runSpacing: 8,
      children: [
        OutlinedButton.icon(
          onPressed: onReadCover,
          icon: busy
              ? const SizedBox(
                  width: 16,
                  height: 16,
                  child: CircularProgressIndicator(strokeWidth: 2),
                )
              : const Icon(Icons.document_scanner_outlined, size: 18),
          label: Text(busy ? 'Reading cover…' : 'Read cover title'),
        ),
        OutlinedButton.icon(
          onPressed: onSearch,
          icon: const Icon(Icons.search, size: 18),
          label: const Text('Search shelf'),
        ),
      ],
    );
  }
}

class _NoticeBar extends StatelessWidget {
  const _NoticeBar({required this.message, required this.onDismiss});

  final String message;
  final VoidCallback onDismiss;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      child: Container(
        padding: const EdgeInsets.only(left: 12, top: 4, bottom: 4, right: 4),
        decoration: BoxDecoration(
          color: scheme.surface,
          borderRadius: BorderRadius.circular(12),
          border: Border.all(color: scheme.outlineVariant),
        ),
        child: Row(
          children: [
            Icon(Icons.info_outline, size: 18, color: scheme.secondary),
            const SizedBox(width: 8),
            Expanded(
              child: Padding(
                padding: const EdgeInsets.symmetric(vertical: 8),
                child: Text(
                  message,
                  style: Theme.of(context).textTheme.bodySmall,
                ),
              ),
            ),
            IconButton(
              onPressed: onDismiss,
              tooltip: 'Dismiss',
              visualDensity: VisualDensity.compact,
              icon: const Icon(Icons.close, size: 18),
            ),
          ],
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Result panels
// ---------------------------------------------------------------------------

class _ScannerCard extends StatelessWidget {
  const _ScannerCard({required this.eyebrow, required this.child});

  final String eyebrow;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return SizedBox(
      width: double.infinity,
      child: Material(
        color: scheme.surface,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(18),
          side: BorderSide(color: scheme.outlineVariant),
        ),
        clipBehavior: Clip.antiAlias,
        child: Padding(
          padding: const EdgeInsets.all(18),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [Eyebrow(eyebrow), const SizedBox(height: 8), child],
          ),
        ),
      ),
    );
  }
}

class _LoadingPanel extends StatelessWidget {
  const _LoadingPanel({required this.message});

  final String message;

  @override
  Widget build(BuildContext context) {
    return _ScannerCard(
      eyebrow: 'One moment',
      child: Semantics(
        liveRegion: true,
        child: Row(
          children: [
            const SizedBox(
              width: 18,
              height: 18,
              child: CircularProgressIndicator(strokeWidth: 2),
            ),
            const SizedBox(width: 12),
            Expanded(
              child: Text(
                message,
                style: Theme.of(context).textTheme.bodyMedium,
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _InlineError extends StatelessWidget {
  const _InlineError({required this.message, this.onRetry});

  final String message;
  final VoidCallback? onRetry;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      child: Container(
        width: double.infinity,
        padding: const EdgeInsets.all(12),
        decoration: BoxDecoration(
          color: scheme.errorContainer.withValues(alpha: .35),
          borderRadius: BorderRadius.circular(12),
          border: Border.all(color: scheme.error.withValues(alpha: .3)),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Icon(Icons.error_outline, size: 18, color: scheme.error),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    message,
                    style: Theme.of(context).textTheme.bodySmall,
                  ),
                ),
              ],
            ),
            if (onRetry != null)
              Padding(
                padding: const EdgeInsets.only(left: 24, top: 2),
                child: TextButton(
                  onPressed: onRetry,
                  style: TextButton.styleFrom(
                    visualDensity: VisualDensity.compact,
                    padding: const EdgeInsets.symmetric(horizontal: 8),
                  ),
                  child: const Text('Try again'),
                ),
              ),
          ],
        ),
      ),
    );
  }
}

class _CodePill extends StatelessWidget {
  const _CodePill({required this.text});

  final String text;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHigh,
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Row(
        children: [
          Icon(Icons.qr_code_2, size: 18, color: scheme.onSurfaceVariant),
          const SizedBox(width: 8),
          Expanded(
            child: SelectableText(
              text,
              style: Theme.of(context).textTheme.labelLarge
                  ?.copyWith(letterSpacing: .8, fontFamily: 'monospace'),
            ),
          ),
        ],
      ),
    );
  }
}

class _GameResultCard extends StatelessWidget {
  const _GameResultCard({
    required this.state,
    required this.onOpen,
    required this.onEditLocation,
    required this.onScanAnother,
  });

  final _LookupGame state;
  final VoidCallback onOpen;
  final VoidCallback onEditLocation;
  final VoidCallback onScanAnother;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final game = state.game;
    final hasLocation = state.location.isNotEmpty;
    return _ScannerCard(
      eyebrow: 'Looked up',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              SizedBox(
                width: 92,
                child: GameCover(
                  imageUrl: game.imageUrl,
                  name: game.name,
                  radius: 12,
                ),
              ),
              const SizedBox(width: 14),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    MetaChip(
                      game.owned
                          ? 'In your collection'
                          : 'Not in your collection',
                      icon: game.owned
                          ? Icons.check_circle_outline
                          : Icons.info_outline,
                    ),
                    const SizedBox(height: 8),
                    Text(
                      game.name,
                      style: Theme.of(context).textTheme.headlineSmall,
                    ),
                    if (game.playerLabel.isNotEmpty ||
                        game.timeLabel.isNotEmpty ||
                        game.year > 0) ...[
                      const SizedBox(height: 4),
                      GameMetaLine(game: game, color: scheme.onSurfaceVariant),
                    ],
                    const SizedBox(height: 8),
                    Wrap(
                      spacing: 6,
                      runSpacing: 4,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        Icon(
                          Icons.place_outlined,
                          size: 15,
                          color: hasLocation
                              ? scheme.primary
                              : scheme.onSurfaceVariant,
                        ),
                        Text(
                          hasLocation ? state.location : 'No location yet',
                          style: Theme.of(context).textTheme.bodyMedium
                              ?.copyWith(
                                color: hasLocation
                                    ? scheme.onSurface
                                    : scheme.onSurfaceVariant,
                                fontStyle: hasLocation
                                    ? FontStyle.normal
                                    : FontStyle.italic,
                                fontWeight: hasLocation
                                    ? FontWeight.w600
                                    : FontWeight.w400,
                              ),
                        ),
                      ],
                    ),
                    if (state.barcode.isNotEmpty) ...[
                      const SizedBox(height: 4),
                      Text(
                        'Barcode · ${state.barcode}',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: Theme.of(context).textTheme.labelSmall?.copyWith(
                          color: scheme.onSurfaceVariant,
                          fontWeight: FontWeight.w500,
                          letterSpacing: .4,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
            ],
          ),
          const SizedBox(height: 16),
          Row(
            children: [
              Expanded(
                child: FilledButton(
                  onPressed: onOpen,
                  child: const Text('Open game'),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: OutlinedButton(
                  onPressed: onEditLocation,
                  style: OutlinedButton.styleFrom(
                    minimumSize: const Size(0, 52),
                  ),
                  child: const Text('Edit location'),
                ),
              ),
            ],
          ),
          const SizedBox(height: 4),
          Align(
            alignment: Alignment.centerLeft,
            child: TextButton.icon(
              onPressed: onScanAnother,
              icon: const Icon(Icons.qr_code_scanner, size: 18),
              label: const Text('Scan another'),
            ),
          ),
        ],
      ),
    );
  }
}

class _LocationResultCard extends StatelessWidget {
  const _LocationResultCard({
    required this.location,
    required this.games,
    required this.onOpenGame,
    required this.onShelveHere,
    required this.onScanAnother,
  });

  final String location;
  final List<Game> games;
  final ValueChanged<Game> onOpenGame;
  final VoidCallback onShelveHere;
  final VoidCallback onScanAnother;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final count = games.length;
    return _ScannerCard(
      eyebrow: 'Location',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.only(top: 3),
                child: Icon(
                  Icons.place_outlined,
                  size: 20,
                  color: scheme.primary,
                ),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  location,
                  style: Theme.of(context).textTheme.headlineSmall,
                ),
              ),
              const SizedBox(width: 8),
              MetaChip('$count ${count == 1 ? 'game' : 'games'}'),
            ],
          ),
          const SizedBox(height: 10),
          if (games.isEmpty)
            Text(
              'No owned games are shelved here yet.',
              style: Theme.of(context).textTheme.bodyMedium
                  ?.copyWith(color: scheme.onSurfaceVariant),
            )
          else ...[
            Text(
              'Owned games on this shelf',
              style: Theme.of(context).textTheme.labelSmall?.copyWith(
                color: scheme.onSurfaceVariant,
                letterSpacing: .8,
                fontWeight: FontWeight.w600,
              ),
            ),
            const SizedBox(height: 4),
            for (final game in games)
              ListTile(
                contentPadding: EdgeInsets.zero,
                leading: SizedBox(
                  width: 34,
                  child: GameCover(
                    imageUrl: game.imageUrl,
                    name: game.name,
                    radius: 6,
                  ),
                ),
                title: Text(
                  game.name,
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                ),
                subtitle: Text(
                  game.location.trim().isEmpty
                      ? 'No location yet'
                      : game.location,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                ),
                trailing: const Icon(Icons.chevron_right),
                onTap: () => onOpenGame(game),
              ),
          ],
          const SizedBox(height: 10),
          Wrap(
            spacing: 8,
            runSpacing: 4,
            children: [
              OutlinedButton.icon(
                onPressed: onShelveHere,
                icon: const Icon(Icons.inventory_2_outlined, size: 18),
                label: const Text('Shelve a game here'),
              ),
              TextButton.icon(
                onPressed: onScanAnother,
                icon: const Icon(Icons.qr_code_scanner, size: 18),
                label: const Text('Scan another'),
              ),
            ],
          ),
        ],
      ),
    );
  }
}

class _CoverMatchPanel extends StatelessWidget {
  const _CoverMatchPanel({
    required this.text,
    required this.matches,
    required this.onSelect,
    required this.onSearch,
    required this.onRetryPhoto,
    required this.onDismiss,
  });

  final String text;
  final List<GameTitleMatch> matches;
  final ValueChanged<Game> onSelect;
  final VoidCallback onSearch;
  final VoidCallback onRetryPhoto;
  final VoidCallback onDismiss;

  String get _snippet {
    final cleaned = text.replaceAll(RegExp(r'\s+'), ' ').trim();
    if (cleaned.length <= 120) return cleaned;
    return '${cleaned.substring(0, 117)}…';
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    if (matches.isEmpty) {
      return _ScannerCard(
        eyebrow: 'Cover title',
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Icon(
                  Icons.search_off,
                  size: 20,
                  color: scheme.onSurfaceVariant,
                ),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    'No close match',
                    style: Theme.of(context).textTheme.titleLarge,
                  ),
                ),
              ],
            ),
            const SizedBox(height: 8),
            Text(
              'We read “$_snippet” from the cover, but it didn’t match a game on your shelf.',
              style: Theme.of(context).textTheme.bodyMedium
                  ?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
            ),
            const SizedBox(height: 12),
            Wrap(
              spacing: 8,
              runSpacing: 6,
              children: [
                FilledButton.icon(
                  onPressed: onSearch,
                  style: FilledButton.styleFrom(
                    minimumSize: const Size(0, 44),
                    padding: const EdgeInsets.symmetric(horizontal: 14),
                  ),
                  icon: const Icon(Icons.search, size: 18),
                  label: const Text('Search collection'),
                ),
                OutlinedButton.icon(
                  onPressed: onRetryPhoto,
                  style: OutlinedButton.styleFrom(
                    minimumSize: const Size(0, 44),
                    padding: const EdgeInsets.symmetric(horizontal: 12),
                  ),
                  icon: const Icon(Icons.photo_camera_outlined, size: 18),
                  label: const Text('Try another photo'),
                ),
                TextButton(onPressed: onDismiss, child: const Text('Dismiss')),
              ],
            ),
          ],
        ),
      );
    }
    return _ScannerCard(
      eyebrow: 'Cover match',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            'Closest matches from the cover',
            style: Theme.of(context).textTheme.titleMedium,
          ),
          const SizedBox(height: 4),
          Text(
            'Read: “$_snippet”',
            maxLines: 2,
            overflow: TextOverflow.ellipsis,
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: scheme.onSurfaceVariant),
          ),
          const SizedBox(height: 10),
          for (var index = 0; index < matches.length; index++) ...[
            _CoverMatchTile(
              match: matches[index],
              best: index == 0,
              onTap: () => onSelect(matches[index].game),
            ),
            if (index != matches.length - 1) const SizedBox(height: 6),
          ],
          const SizedBox(height: 8),
          Wrap(
            spacing: 8,
            runSpacing: 4,
            children: [
              TextButton.icon(
                onPressed: onSearch,
                icon: const Icon(Icons.search, size: 18),
                label: const Text('Search collection'),
              ),
              TextButton.icon(
                onPressed: onRetryPhoto,
                icon: const Icon(Icons.photo_camera_outlined, size: 18),
                label: const Text('Scan another cover'),
              ),
              TextButton(onPressed: onDismiss, child: const Text('Dismiss')),
            ],
          ),
        ],
      ),
    );
  }
}

class _CoverMatchTile extends StatelessWidget {
  const _CoverMatchTile({
    required this.match,
    required this.best,
    required this.onTap,
  });

  final GameTitleMatch match;
  final bool best;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final game = match.game;
    final location = game.location.trim();
    return Semantics(
      button: true,
      label:
          '${game.name}, ${location.isEmpty ? 'no location yet' : location}'
          '${best ? ', best match' : ''}',
      child: Material(
        color: best ? scheme.primaryContainer : scheme.surfaceContainerHigh,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(12),
          side: BorderSide(
            color: best
                ? scheme.primary.withValues(alpha: .45)
                : scheme.outlineVariant,
          ),
        ),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.all(10),
            child: Row(
              children: [
                SizedBox(
                  width: 36,
                  child: GameCover(
                    imageUrl: game.imageUrl,
                    name: game.name,
                    radius: 6,
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        game.name,
                        maxLines: 2,
                        overflow: TextOverflow.ellipsis,
                        style: Theme.of(context).textTheme.titleMedium,
                      ),
                      const SizedBox(height: 2),
                      Row(
                        children: [
                          Icon(
                            Icons.place_outlined,
                            size: 13,
                            color: scheme.onSurfaceVariant,
                          ),
                          const SizedBox(width: 4),
                          Expanded(
                            child: Text(
                              location.isEmpty ? 'No location yet' : location,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: Theme.of(context).textTheme.bodySmall
                                  ?.copyWith(color: scheme.onSurfaceVariant),
                            ),
                          ),
                        ],
                      ),
                      if (best)
                        Padding(
                          padding: const EdgeInsets.only(top: 3),
                          child: Text(
                            'BEST MATCH',
                            style: Theme.of(context).textTheme.labelSmall
                                ?.copyWith(
                                  color: scheme.primary,
                                  fontSize: 9,
                                  letterSpacing: 1.1,
                                ),
                          ),
                        ),
                    ],
                  ),
                ),
                const SizedBox(width: 6),
                Icon(Icons.chevron_right, color: scheme.onSurfaceVariant),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Barcode linking
// ---------------------------------------------------------------------------

class _BarcodeLinkPanel extends ConsumerStatefulWidget {
  const _BarcodeLinkPanel({required this.barcode, required this.onLinked});

  final String barcode;
  final ValueChanged<GameDetail> onLinked;

  @override
  ConsumerState<_BarcodeLinkPanel> createState() => _BarcodeLinkPanelState();
}

class _BarcodeLinkPanelState extends ConsumerState<_BarcodeLinkPanel> {
  bool _linking = false;
  String? _linkError;
  Game? _lastAttempt;

  Future<void> _confirmAndLink(Game game) async {
    if (_linking) return;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: const Text('Link this barcode?'),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text('Link this barcode to ${game.name}?'),
              const SizedBox(height: 10),
              _CodePill(text: widget.barcode),
              const SizedBox(height: 10),
              Text(
                'Any barcode already linked to ${game.name} will be replaced.',
                style: Theme.of(context).textTheme.bodySmall?.copyWith(
                  color: Theme.of(context).colorScheme.onSurfaceVariant,
                ),
              ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dialogContext, false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dialogContext, true),
            child: const Text('Link barcode'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    await _link(game);
  }

  Future<void> _link(Game game) async {
    if (_linking) return;
    setState(() {
      _linking = true;
      _linkError = null;
      _lastAttempt = game;
    });
    try {
      final detail = await ref.read(apiClientProvider).patchGame(game.id, {
        'barcode': widget.barcode,
      });
      if (!mounted) return;
      setState(() => _linking = false);
      widget.onLinked(detail);
    } on ApiException catch (error) {
      if (!mounted) return;
      setState(() {
        _linking = false;
        _linkError = error.isConflict
            ? 'That barcode is already linked to another game. Choose another '
                  'game or clear the existing link first.'
            : 'Could not link the barcode: ${error.message}';
      });
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _linking = false;
        _linkError =
            'Could not link the barcode. Check your connection and try again.';
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return _ScannerCard(
      eyebrow: 'Unknown barcode',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            'This barcode isn’t linked yet',
            style: Theme.of(context).textTheme.titleLarge,
          ),
          const SizedBox(height: 6),
          Text(
            'Link it to a game on your shelf so the next scan finds it straight away.',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
          ),
          const SizedBox(height: 10),
          _CodePill(text: widget.barcode),
          if (_linkError != null) ...[
            const SizedBox(height: 12),
            _InlineError(
              message: _linkError!,
              onRetry: _linking || _lastAttempt == null
                  ? null
                  : () => _link(_lastAttempt!),
            ),
          ],
          if (_linking) ...[
            const SizedBox(height: 12),
            Semantics(
              liveRegion: true,
              child: Row(
                children: [
                  const SizedBox(
                    width: 16,
                    height: 16,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      'Linking barcode…',
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                  ),
                ],
              ),
            ),
          ],
          const SizedBox(height: 12),
          const Eyebrow('Choose the game'),
          const SizedBox(height: 6),
          _CollectionSearchPanel(
            key: const ValueKey('barcode-link-search'),
            hintText: 'Search owned games…',
            enabled: !_linking,
            onSelected: _confirmAndLink,
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Collection search
// ---------------------------------------------------------------------------

class _CollectionSearchPanel extends ConsumerStatefulWidget {
  const _CollectionSearchPanel({
    super.key,
    required this.onSelected,
    this.hintText = 'Search owned games…',
    this.enabled = true,
  });

  final ValueChanged<Game> onSelected;
  final String hintText;
  final bool enabled;

  @override
  ConsumerState<_CollectionSearchPanel> createState() =>
      _CollectionSearchPanelState();
}

class _CollectionSearchPanelState
    extends ConsumerState<_CollectionSearchPanel> {
  final _controller = TextEditingController();
  Timer? _debounce;
  String _query = '';
  bool _loading = false;
  String? _error;
  List<Game>? _games;
  int _searchToken = 0;

  @override
  void dispose() {
    _debounce?.cancel();
    _controller.dispose();
    super.dispose();
  }

  void _onChanged(String value) {
    final query = value.trim();
    _debounce?.cancel();
    final token = ++_searchToken;
    setState(() {
      _query = query;
      _error = null;
      _games = null;
      _loading = query.isNotEmpty;
    });
    if (query.isEmpty) return;
    _debounce = Timer(const Duration(milliseconds: 320), () {
      unawaited(_search(query, token));
    });
  }

  void _retry() {
    if (_query.isEmpty) return;
    final token = ++_searchToken;
    setState(() {
      _loading = true;
      _error = null;
    });
    unawaited(_search(_query, token));
  }

  Future<void> _search(String query, int token) async {
    try {
      final page = await ref
          .read(apiClientProvider)
          .games(query: query, status: 'owned', limit: 40);
      if (!mounted || token != _searchToken) return;
      setState(() {
        _loading = false;
        _games = page.items;
        _error = null;
      });
    } catch (error) {
      if (!mounted || token != _searchToken) return;
      setState(() {
        _loading = false;
        _games = null;
        _error = error is ApiException && error.message.trim().isNotEmpty
            ? error.message
            : 'Could not search your shelf. Check your connection and try again.';
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        TextField(
          controller: _controller,
          enabled: widget.enabled,
          onChanged: _onChanged,
          textInputAction: TextInputAction.search,
          decoration: InputDecoration(
            hintText: widget.hintText,
            prefixIcon: const Icon(Icons.search),
            suffixIcon: _loading
                ? const Padding(
                    padding: EdgeInsets.all(14),
                    child: SizedBox(
                      width: 18,
                      height: 18,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    ),
                  )
                : null,
          ),
        ),
        const SizedBox(height: 8),
        if (_query.isEmpty)
          Text(
            'Type a game name to search your owned collection.',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: scheme.onSurfaceVariant),
          )
        else if (_loading)
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 8),
            child: Row(
              children: [
                const SizedBox(
                  width: 16,
                  height: 16,
                  child: CircularProgressIndicator(strokeWidth: 2),
                ),
                const SizedBox(width: 8),
                Text(
                  'Searching your shelf…',
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              ],
            ),
          )
        else if (_error != null)
          _InlineError(message: _error!, onRetry: _retry)
        else if (_games != null && _games!.isEmpty)
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 4),
            child: Text(
              'No owned games match “$_query”. Try a shorter name or different spelling.',
              style: Theme.of(context).textTheme.bodySmall
                  ?.copyWith(color: scheme.onSurfaceVariant),
            ),
          )
        else if (_games != null)
          ConstrainedBox(
            constraints: const BoxConstraints(maxHeight: 300),
            child: ListView.separated(
              shrinkWrap: true,
              itemCount: _games!.length,
              separatorBuilder: (_, _) => const SizedBox(height: 4),
              itemBuilder: (context, index) {
                final game = _games![index];
                final location = game.location.trim();
                return ListTile(
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(12),
                  ),
                  contentPadding: const EdgeInsets.symmetric(horizontal: 4),
                  leading: SizedBox(
                    width: 34,
                    child: GameCover(
                      imageUrl: game.imageUrl,
                      name: game.name,
                      radius: 6,
                    ),
                  ),
                  title: Text(
                    game.name,
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                  ),
                  subtitle: Text(
                    location.isEmpty ? 'No location yet' : location,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                  trailing: const Icon(Icons.chevron_right),
                  onTap: widget.enabled ? () => widget.onSelected(game) : null,
                );
              },
            ),
          ),
      ],
    );
  }
}

// ---------------------------------------------------------------------------
// Location editor sheet
// ---------------------------------------------------------------------------

class _LocationEditSheet extends ConsumerStatefulWidget {
  const _LocationEditSheet({
    required this.gameId,
    required this.gameName,
    required this.initialLocation,
  });

  final int gameId;
  final String gameName;
  final String initialLocation;

  @override
  ConsumerState<_LocationEditSheet> createState() => _LocationEditSheetState();
}

class _LocationEditSheetState extends ConsumerState<_LocationEditSheet> {
  late final TextEditingController _location;
  bool _saving = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _location = TextEditingController(text: widget.initialLocation);
  }

  @override
  void dispose() {
    _location.dispose();
    super.dispose();
  }

  Future<void> _save() async {
    if (_saving) return;
    setState(() {
      _saving = true;
      _error = null;
    });
    final value = _location.text.trim();
    try {
      final detail = await ref.read(apiClientProvider).patchGame(
        widget.gameId,
        {'location': value},
      );
      if (!mounted) return;
      final saved = _detailLocationOf(detail, fallback: value);
      Navigator.pop(context, saved);
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _error = error is ApiException && error.message.trim().isNotEmpty
            ? error.message
            : 'Could not save the location. Check your connection and try again.';
      });
    }
  }

  String _detailLocationOf(GameDetail detail, {required String fallback}) {
    if (fallback.isEmpty) return '';
    final shelf = detail.location.trim();
    if (shelf.isNotEmpty) return shelf;
    final game = detail.game.location.trim();
    return game.isNotEmpty ? game : fallback;
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: EdgeInsets.fromLTRB(
        20,
        18,
        20,
        MediaQuery.viewInsetsOf(context).bottom + 20,
      ),
      child: SingleChildScrollView(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Row(
              children: [
                Expanded(
                  child: Text(
                    'Edit location',
                    style: Theme.of(context).textTheme.headlineSmall,
                  ),
                ),
                IconButton(
                  onPressed: _saving ? null : () => Navigator.pop(context),
                  tooltip: 'Close',
                  icon: const Icon(Icons.close),
                ),
              ],
            ),
            const SizedBox(height: 2),
            Text(
              widget.gameName,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: Theme.of(context).textTheme.bodyMedium
                  ?.copyWith(color: scheme.onSurfaceVariant),
            ),
            const SizedBox(height: 14),
            TextField(
              controller: _location,
              enabled: !_saving,
              autofocus: true,
              textInputAction: TextInputAction.done,
              textCapitalization: TextCapitalization.words,
              onSubmitted: (_) => _save(),
              decoration: const InputDecoration(
                labelText: 'Location',
                hintText: 'Living room, game cupboard…',
                prefixIcon: Icon(Icons.place_outlined),
              ),
            ),
            const SizedBox(height: 6),
            Text(
              'Leave this empty to mark the game as having no location.',
              style: Theme.of(context).textTheme.bodySmall
                  ?.copyWith(color: scheme.onSurfaceVariant),
            ),
            if (_error != null) ...[
              const SizedBox(height: 12),
              _InlineError(message: _error!),
            ],
            const SizedBox(height: 18),
            Row(
              children: [
                TextButton(
                  onPressed: _saving ? null : () => Navigator.pop(context),
                  child: const Text('Cancel'),
                ),
                const Spacer(),
                FilledButton(
                  onPressed: _saving ? null : _save,
                  child: _saving
                      ? const SizedBox(
                          width: 18,
                          height: 18,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Text('Save location'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
