import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:printing/printing.dart';

import '../api/models.dart';
import '../providers.dart';
import '../scanner/label_pdf.dart';
import '../widgets/common.dart';

/// Prints or shares the generated label sheet. Abstracted so widget tests can
/// exercise the screen without the platform printing plugins.
abstract interface class LabelSheetOutput {
  Future<bool> printPdf(
    Uint8List bytes, {
    required String filename,
    required String name,
  });

  Future<bool> sharePdf(
    Uint8List bytes, {
    required String filename,
    String? subject,
    String? body,
  });
}

class PrintingLabelSheetOutput implements LabelSheetOutput {
  const PrintingLabelSheetOutput();

  @override
  Future<bool> printPdf(
    Uint8List bytes, {
    required String filename,
    required String name,
  }) {
    return Printing.layoutPdf(name: name, onLayout: (_) async => bytes);
  }

  @override
  Future<bool> sharePdf(
    Uint8List bytes, {
    required String filename,
    String? subject,
    String? body,
  }) {
    return Printing.sharePdf(
      bytes: bytes,
      filename: filename,
      subject: subject,
      body: body,
    );
  }
}

enum _LabelTab { games, locations }

enum _LabelOutputAction { print, share }

class QrLabelsScreen extends ConsumerStatefulWidget {
  const QrLabelsScreen({
    super.key,
    this.output = const PrintingLabelSheetOutput(),
  });

  final LabelSheetOutput output;

  @override
  ConsumerState<QrLabelsScreen> createState() => _QrLabelsScreenState();
}

class _QrLabelsScreenState extends ConsumerState<QrLabelsScreen> {
  static const _filename = 'the-shelf-labels.pdf';

  final _selectedGameIds = <int>{};
  final _selectedLocations = <String>{};
  final _customLocations = <String>[];
  final _customLocationController = TextEditingController();

  _LabelTab _tab = _LabelTab.games;
  _LabelOutputAction? _busyAction;
  String? _outputError;

  @override
  void dispose() {
    _customLocationController.dispose();
    super.dispose();
  }

  List<String> _availableLocations(List<Game> games) {
    final locations = [...distinctLocations(games)];
    for (final raw in _customLocations) {
      final location = raw.trim();
      if (location.isEmpty) continue;
      final exists = locations.any(
        (item) => item.toLowerCase() == location.toLowerCase(),
      );
      if (!exists) locations.add(location);
    }
    locations.sort((a, b) => a.toLowerCase().compareTo(b.toLowerCase()));
    return locations;
  }

  List<QrLabel> _selectedLabels(List<Game> games) {
    final selectedGames =
        games.where((game) => _selectedGameIds.contains(game.id)).toList()
          ..sort(
            (a, b) => a.name.toLowerCase().compareTo(b.name.toLowerCase()),
          );
    final locations = _availableLocations(games)
        .where(_selectedLocations.contains)
        .toList();
    return [
      ...buildGameLabels(selectedGames),
      ...buildLocationLabels(locations),
    ];
  }

  void _toggleGame(int id, bool selected) {
    setState(() {
      if (selected) {
        _selectedGameIds.add(id);
      } else {
        _selectedGameIds.remove(id);
      }
    });
  }

  void _toggleLocation(String location, bool selected) {
    setState(() {
      if (selected) {
        _selectedLocations.add(location);
      } else {
        _selectedLocations.remove(location);
      }
    });
  }

  void _selectAllGames(List<Game> games) {
    setState(() {
      _selectedGameIds
        ..clear()
        ..addAll(games.map((game) => game.id));
    });
  }

  void _clearGames() {
    setState(_selectedGameIds.clear);
  }

  void _addCustomLocation(List<Game> games) {
    final location = _customLocationController.text.trim();
    if (location.isEmpty) return;
    final available = _availableLocations(games);
    final existing = available.where(
      (item) => item.toLowerCase() == location.toLowerCase(),
    );
    if (existing.isNotEmpty) {
      setState(() {
        _selectedLocations.add(existing.first);
        _customLocationController.clear();
      });
      if (mounted) {
        showShelfSnack(context, 'That location is already listed.');
      }
      return;
    }
    setState(() {
      _customLocations.add(location);
      _selectedLocations.add(location);
      _customLocationController.clear();
    });
    FocusScope.of(context).unfocus();
  }

  Future<void> _runOutput(
    _LabelOutputAction action,
    List<QrLabel> labels,
  ) async {
    if (_busyAction != null || labels.isEmpty) return;
    setState(() {
      _busyAction = action;
      _outputError = null;
    });
    final Uint8List bytes;
    try {
      bytes = await buildLabelSheetPdf(labels, title: 'The Shelf');
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _busyAction = null;
        _outputError = 'Could not create the label sheet. Try again.';
      });
      return;
    }
    if (!mounted) return;
    try {
      final bool ok;
      if (action == _LabelOutputAction.print) {
        ok = await widget.output.printPdf(
          bytes,
          filename: _filename,
          name: 'The Shelf labels',
        );
      } else {
        ok = await widget.output.sharePdf(
          bytes,
          filename: _filename,
          subject: 'The Shelf QR labels',
          body: 'QR labels for game boxes and shelf locations.',
        );
      }
      if (!mounted) return;
      setState(() => _busyAction = null);
      if (ok) {
        showShelfSnack(
          context,
          action == _LabelOutputAction.print
              ? 'Sent to the printer.'
              : 'Label sheet shared.',
        );
      }
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _busyAction = null;
        _outputError = action == _LabelOutputAction.print
            ? 'Could not open the print dialog. Try again.'
            : 'Could not share the label sheet. Try again.';
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final owned = ref.watch(ownedGamesProvider);
    final games = owned.value ?? const <Game>[];
    final locations = _availableLocations(games);
    final labels = _selectedLabels(games);
    final selectedGameCount = games
        .where((game) => _selectedGameIds.contains(game.id))
        .length;
    final selectedLocationCount = locations
        .where(_selectedLocations.contains)
        .length;
    final busy = _busyAction != null;

    return Scaffold(
      body: SafeArea(
        child: Column(
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(8, 4, 12, 4),
              child: Row(
                children: [
                  IconButton(
                    onPressed: () => Navigator.of(context).maybePop(),
                    tooltip: 'Back',
                    icon: const Icon(Icons.arrow_back),
                  ),
                  Text(
                    'QR labels',
                    style: Theme.of(context).textTheme.headlineSmall,
                  ),
                  const Spacer(),
                ],
              ),
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 4, 20, 0),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  const Eyebrow('PRINT & SHELVE'),
                  const SizedBox(height: 6),
                  Text(
                    'Label sheet.',
                    style: Theme.of(context).textTheme.displaySmall,
                  ),
                  const SizedBox(height: 8),
                  Text(
                    'Stick a QR label on each game box and on each shelf. '
                    'Labels print three across on A4 paper.',
                    style: Theme.of(context).textTheme.bodySmall
                        ?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
                  ),
                  const SizedBox(height: 14),
                  SegmentedButton<_LabelTab>(
                    expandedInsets: EdgeInsets.zero,
                    showSelectedIcon: false,
                    segments: const [
                      ButtonSegment(
                        value: _LabelTab.games,
                        icon: Icon(Icons.style_outlined),
                        label: Text('Games'),
                      ),
                      ButtonSegment(
                        value: _LabelTab.locations,
                        icon: Icon(Icons.place_outlined),
                        label: Text('Locations'),
                      ),
                    ],
                    selected: {_tab},
                    onSelectionChanged: (value) =>
                        setState(() => _tab = value.first),
                  ),
                  const SizedBox(height: 10),
                  if (_tab == _LabelTab.games)
                    _GamesControls(
                      total: games.length,
                      selected: selectedGameCount,
                      onSelectAll: games.isEmpty || busy
                          ? null
                          : () => _selectAllGames(games),
                      onClear: selectedGameCount == 0 || busy
                          ? null
                          : _clearGames,
                    )
                  else
                    _LocationAdder(
                      controller: _customLocationController,
                      enabled: !busy,
                      onAdd: () => _addCustomLocation(games),
                    ),
                ],
              ),
            ),
            const SizedBox(height: 10),
            Expanded(
              child: owned.when(
                loading: () => const Center(child: CircularProgressIndicator()),
                error: (error, _) => Padding(
                  padding: const EdgeInsets.fromLTRB(20, 4, 20, 12),
                  child: SingleChildScrollView(
                    child: ErrorView(
                      message: '$error',
                      onRetry: () => ref.invalidate(ownedGamesProvider),
                    ),
                  ),
                ),
                data: (games) => _buildList(games, locations, busy),
              ),
            ),
            _BottomBar(
              labels: labels,
              selectedGameCount: selectedGameCount,
              selectedLocationCount: selectedLocationCount,
              busyAction: _busyAction,
              error: _outputError,
              onPrint: labels.isEmpty || busy
                  ? null
                  : () => _runOutput(_LabelOutputAction.print, labels),
              onShare: labels.isEmpty || busy
                  ? null
                  : () => _runOutput(_LabelOutputAction.share, labels),
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildList(List<Game> games, List<String> locations, bool busy) {
    if (_tab == _LabelTab.games) {
      if (games.isEmpty) {
        return ListView(
          padding: const EdgeInsets.fromLTRB(20, 4, 20, 16),
          children: const [
            EmptyState(
              title: 'No games to label yet',
              message: 'Owned games show up here. Sync your shelf, then print a label for each box.',
              icon: Icons.style_outlined,
            ),
          ],
        );
      }
      final scheme = Theme.of(context).colorScheme;
      return Padding(
        padding: const EdgeInsets.fromLTRB(20, 0, 20, 10),
        child: Material(
          color: scheme.surface,
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(18),
            side: BorderSide(color: scheme.outlineVariant),
          ),
          clipBehavior: Clip.antiAlias,
          child: ListView.separated(
            padding: const EdgeInsets.symmetric(vertical: 4),
            itemCount: games.length,
            separatorBuilder: (_, _) => Divider(
              height: 1,
              indent: 58,
              color: scheme.outlineVariant.withValues(alpha: .6),
            ),
            itemBuilder: (context, index) {
              final game = games[index];
              final selected = _selectedGameIds.contains(game.id);
              final location = game.location.trim();
              return CheckboxListTile(
                value: selected,
                onChanged: busy
                    ? null
                    : (value) => _toggleGame(game.id, value ?? false),
                controlAffinity: ListTileControlAffinity.leading,
                contentPadding: const EdgeInsets.only(left: 6, right: 12),
                secondary: SizedBox(
                  width: 36,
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
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              );
            },
          ),
        ),
      );
    }

    if (locations.isEmpty) {
      return ListView(
        padding: const EdgeInsets.fromLTRB(20, 4, 20, 16),
        children: const [
          EmptyState(
            title: 'No locations yet',
            message: 'Shelve a game or add a location above to print a QR label for the shelf itself.',
            icon: Icons.place_outlined,
          ),
        ],
      );
    }
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.fromLTRB(20, 0, 20, 10),
      child: Material(
        color: scheme.surface,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(18),
          side: BorderSide(color: scheme.outlineVariant),
        ),
        clipBehavior: Clip.antiAlias,
        child: ListView.separated(
          padding: const EdgeInsets.symmetric(vertical: 4),
          itemCount: locations.length,
          separatorBuilder: (_, _) => Divider(
            height: 1,
            indent: 54,
            color: scheme.outlineVariant.withValues(alpha: .6),
          ),
          itemBuilder: (context, index) {
            final location = locations[index];
            final selected = _selectedLocations.contains(location);
            final count = games
                .where(
                  (game) =>
                      game.location.trim().toLowerCase() ==
                      location.toLowerCase(),
                )
                .length;
            final countLabel = count == 0
                ? 'No games shelved here yet'
                : '$count ${count == 1 ? 'game' : 'games'} on this shelf';
            return CheckboxListTile(
              value: selected,
              onChanged: busy
                  ? null
                  : (value) => _toggleLocation(location, value ?? false),
              controlAffinity: ListTileControlAffinity.leading,
              contentPadding: const EdgeInsets.only(left: 6, right: 12),
              title: Text(
                location,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
              ),
              subtitle: Text(
                countLabel,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: scheme.onSurfaceVariant),
              ),
            );
          },
        ),
      ),
    );
  }
}

class _GamesControls extends StatelessWidget {
  const _GamesControls({
    required this.total,
    required this.selected,
    required this.onSelectAll,
    required this.onClear,
  });

  final int total;
  final int selected;
  final VoidCallback? onSelectAll;
  final VoidCallback? onClear;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Row(
      children: [
        Expanded(
          child: Text(
            total == 0
                ? 'No owned games'
                : '$selected of $total ${total == 1 ? 'game' : 'games'} selected',
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: Theme.of(context).textTheme.labelMedium
                ?.copyWith(color: scheme.onSurfaceVariant),
          ),
        ),
        TextButton(
          onPressed: onSelectAll,
          style: TextButton.styleFrom(
            visualDensity: VisualDensity.compact,
            padding: const EdgeInsets.symmetric(horizontal: 8),
          ),
          child: const Text('Select all'),
        ),
        TextButton(
          onPressed: onClear,
          style: TextButton.styleFrom(
            visualDensity: VisualDensity.compact,
            padding: const EdgeInsets.symmetric(horizontal: 8),
          ),
          child: const Text('Clear'),
        ),
      ],
    );
  }
}

class _LocationAdder extends StatelessWidget {
  const _LocationAdder({
    required this.controller,
    required this.enabled,
    required this.onAdd,
  });

  final TextEditingController controller;
  final bool enabled;
  final VoidCallback onAdd;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Expanded(
          child: TextField(
            controller: controller,
            enabled: enabled,
            textInputAction: TextInputAction.done,
            textCapitalization: TextCapitalization.words,
            onSubmitted: (_) => onAdd(),
            decoration: const InputDecoration(
              labelText: 'Add a location',
              hintText: 'Attic, spare room…',
              prefixIcon: Icon(Icons.place_outlined),
            ),
          ),
        ),
        const SizedBox(width: 8),
        FilledButton(
          onPressed: enabled ? onAdd : null,
          style: FilledButton.styleFrom(
            minimumSize: const Size(64, 52),
            padding: const EdgeInsets.symmetric(horizontal: 16),
          ),
          child: const Text('Add'),
        ),
      ],
    );
  }
}

class _BottomBar extends StatelessWidget {
  const _BottomBar({
    required this.labels,
    required this.selectedGameCount,
    required this.selectedLocationCount,
    required this.busyAction,
    required this.error,
    required this.onPrint,
    required this.onShare,
  });

  final List<QrLabel> labels;
  final int selectedGameCount;
  final int selectedLocationCount;
  final _LabelOutputAction? busyAction;
  final String? error;
  final VoidCallback? onPrint;
  final VoidCallback? onShare;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final count = labels.length;
    final summary = count == 0
        ? 'No labels selected'
        : '$count ${count == 1 ? 'label' : 'labels'} ready';
    final breakdown = [
      '$selectedGameCount ${selectedGameCount == 1 ? 'game' : 'games'}',
      '$selectedLocationCount ${selectedLocationCount == 1 ? 'location' : 'locations'}',
    ].join(' · ');
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.fromLTRB(20, 12, 20, 14),
      decoration: BoxDecoration(
        color: scheme.surface,
        border: Border(top: BorderSide(color: scheme.outlineVariant)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        mainAxisSize: MainAxisSize.min,
        children: [
          if (labels.isNotEmpty) ...[
            SizedBox(
              height: 30,
              child: ListView.separated(
                scrollDirection: Axis.horizontal,
                itemCount: labels.length,
                separatorBuilder: (_, _) => const SizedBox(width: 6),
                itemBuilder: (context, index) {
                  final label = labels[index];
                  return Container(
                    padding: const EdgeInsets.symmetric(horizontal: 10),
                    decoration: BoxDecoration(
                      color: scheme.surfaceContainerHigh,
                      borderRadius: BorderRadius.circular(999),
                      border: Border.all(color: scheme.outlineVariant),
                    ),
                    alignment: Alignment.center,
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Icon(
                          Icons.qr_code_2,
                          size: 14,
                          color: scheme.onSurfaceVariant,
                        ),
                        const SizedBox(width: 5),
                        Text(
                          label.caption,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: Theme.of(context).textTheme.labelMedium,
                        ),
                      ],
                    ),
                  );
                },
              ),
            ),
            const SizedBox(height: 8),
          ],
          Semantics(
            liveRegion: true,
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.baseline,
              textBaseline: TextBaseline.alphabetic,
              children: [
                Expanded(
                  child: Text(
                    summary,
                    style: Theme.of(context).textTheme.titleMedium,
                  ),
                ),
                if (count > 0)
                  Text(
                    breakdown,
                    style: Theme.of(context).textTheme.labelSmall?.copyWith(
                      color: scheme.onSurfaceVariant,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
              ],
            ),
          ),
          if (error != null) ...[
            const SizedBox(height: 8),
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
              decoration: BoxDecoration(
                color: scheme.errorContainer.withValues(alpha: .35),
                borderRadius: BorderRadius.circular(12),
                border: Border.all(color: scheme.error.withValues(alpha: .3)),
              ),
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Icon(Icons.error_outline, size: 18, color: scheme.error),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      error!,
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                  ),
                ],
              ),
            ),
          ],
          const SizedBox(height: 10),
          Row(
            children: [
              Expanded(
                child: FilledButton.icon(
                  onPressed: onPrint,
                  style: FilledButton.styleFrom(
                    minimumSize: const Size(0, 48),
                    padding: const EdgeInsets.symmetric(horizontal: 12),
                  ),
                  icon: busyAction == _LabelOutputAction.print
                      ? const SizedBox(
                          width: 16,
                          height: 16,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Icon(Icons.print_outlined, size: 18),
                  label: Text(
                    busyAction == _LabelOutputAction.print
                        ? 'Preparing…'
                        : 'Print',
                  ),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: OutlinedButton.icon(
                  onPressed: onShare,
                  style: OutlinedButton.styleFrom(
                    minimumSize: const Size(0, 48),
                    padding: const EdgeInsets.symmetric(horizontal: 12),
                  ),
                  icon: busyAction == _LabelOutputAction.share
                      ? const SizedBox(
                          width: 16,
                          height: 16,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        )
                      : const Icon(Icons.ios_share, size: 18),
                  label: Text(
                    busyAction == _LabelOutputAction.share
                        ? 'Preparing…'
                        : 'Share PDF',
                  ),
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }
}
