import 'dart:async';
import 'dart:math';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/models.dart';
import '../providers.dart';
import '../telemetry/telemetry.dart';
import '../theme/tokens.dart';
import '../widgets/common.dart';
import '../widgets/game_card.dart';
import '../widgets/game_picker.dart';
import 'game_detail_screen.dart';
import 'play_form_screen.dart';
import 'scanner_screen.dart';

class ShelfScreen extends ConsumerStatefulWidget {
  const ShelfScreen({super.key});

  @override
  ConsumerState<ShelfScreen> createState() => _ShelfScreenState();
}

class _ShelfScreenState extends ConsumerState<ShelfScreen> {
  final _search = TextEditingController();
  Timer? _debounce;
  String _status = '';
  String _sort = 'name';
  String _query = '';
  _ShelfFilters _filters = const _ShelfFilters();

  GameQuery _currentQuery() => GameQuery(
    search: _query,
    status: _status,
    sort: _sort,
    players: _filters.players,
    maxPlaytime: _filters.maxPlaytime,
    minWeight: _filters.minWeight,
    maxWeight: _filters.maxWeight,
    category: _filters.category,
    mechanic: _filters.mechanic,
  );

  @override
  void dispose() {
    _debounce?.cancel();
    _search.dispose();
    super.dispose();
  }

  Future<void> _logPlay() async {
    final game = await showGamePicker(context);
    if (game == null || !mounted) return;
    final saved = await Navigator.of(
      context,
    ).push<bool>(MaterialPageRoute(builder: (_) => PlayFormScreen(game: game)));
    if (saved == true && mounted) showShelfSnack(context, 'Play logged.');
  }

  Future<void> _openScanner() async {
    await Navigator.of(context)
        .push<void>(MaterialPageRoute(builder: (_) => const ScannerScreen()));
    if (!mounted) return;
    ref.invalidate(gamesProvider);
    ref.invalidate(ownedGamesProvider);
    ref.invalidate(statsProvider(DateTime.now().year));
  }

  Future<void> _pickForTonight(List<Game> items) async {
    final owned = items.where((game) => game.owned).toList();
    if (owned.isEmpty) {
      showShelfSnack(context, 'No owned games match the current view.');
      return;
    }
    var pick = owned[Random().nextInt(owned.length)];
    while (true) {
      if (!mounted) return;
      final sheetBackground = Theme.of(context).colorScheme.surface;
      final choice = await showModalBottomSheet<String>(
        context: context,
        isScrollControlled: true,
        backgroundColor: sheetBackground,
        builder: (_) => _TonightPickSheet(game: pick, total: owned.length),
      );
      if (!mounted || choice == null) return;
      if (choice == 'shuffle') {
        final next = owned[Random().nextInt(owned.length)];
        if (owned.length > 1 && next.id == pick.id) {
          pick = owned[(owned.indexOf(pick) + 1) % owned.length];
        } else {
          pick = next;
        }
        continue;
      }
      if (choice == 'play') {
        final saved = await Navigator.of(context).push<bool>(
          MaterialPageRoute(builder: (_) => PlayFormScreen(game: pick)),
        );
        if (saved == true && mounted) showShelfSnack(context, 'Play logged.');
      } else if (choice == 'open') {
        await Navigator.of(context).push(
          MaterialPageRoute(
            builder: (_) => GameDetailScreen(gameId: pick.id, initial: pick),
          ),
        );
      }
      return;
    }
  }

  void _onSearch(String value) {
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 320), () {
      if (!mounted) return;
      setState(() => _query = value.trim());
      if (_query.isNotEmpty) {
        Telemetry.instance.track('shelf_search', {'has_query': true});
      }
    });
  }

  Future<void> _refresh() async {
    final query = _currentQuery();
    try {
      ref.invalidate(gamesProvider(query));
      await ref.read(gamesProvider(query).future);
      ref.invalidate(statsProvider(DateTime.now().year));
    } catch (_) {}
  }

  Future<void> _openFilters() async {
    final result = await showModalBottomSheet<_ShelfFilters>(
      context: context,
      isScrollControlled: true,
      backgroundColor: Theme.of(context).colorScheme.surface,
      builder: (_) => _FilterSheet(initial: _filters),
    );
    if (result == null || !mounted) return;
    setState(() => _filters = result);
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final query = _currentQuery();
    final games = ref.watch(gamesProvider(query));
    final stats = ref.watch(statsProvider(DateTime.now().year)).value;
    final profile = ref.watch(authProfileProvider);
    return Scaffold(
      body: SafeArea(
        bottom: false,
        child: RefreshIndicator(
          onRefresh: _refresh,
          color: scheme.primary,
          child: CustomScrollView(
            physics: const AlwaysScrollableScrollPhysics(),
            slivers: [
              SliverToBoxAdapter(
                child: _Header(
                  stats: stats,
                  initials: profile?.initials ?? 'S',
                  name: profile?.name ?? 'Reader',
                  onScan: _openScanner,
                  onLogPlay: _logPlay,
                ),
              ),
              SliverToBoxAdapter(
                child: Padding(
                  padding: const EdgeInsets.fromLTRB(20, 8, 20, 0),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      TextField(
                        controller: _search,
                        onChanged: _onSearch,
                        textInputAction: TextInputAction.search,
                        decoration: InputDecoration(
                          hintText: 'Search games, designers, mechanics…',
                          prefixIcon: const Icon(Icons.search),
                          suffixIcon: _search.text.isEmpty
                              ? null
                              : IconButton(
                                  tooltip: 'Clear search',
                                  icon: const Icon(Icons.close, size: 18),
                                  onPressed: () {
                                    _search.clear();
                                    _onSearch('');
                                  },
                                ),
                        ),
                      ),
                      const SizedBox(height: 14),
                      SingleChildScrollView(
                        scrollDirection: Axis.horizontal,
                        child: Row(
                          children: [
                            for (final status in const [
                              ('', 'All'),
                              ('unplayed', 'Unplayed'),
                              ('wishlist', 'Wishlist'),
                              ('favorite', 'Favourites'),
                            ])
                              Padding(
                                padding: const EdgeInsets.only(right: 8),
                                child: ChoiceChip(
                                  label: Text(status.$2),
                                  selected: _status == status.$1,
                                  onSelected: (_) =>
                                      setState(() => _status = status.$1),
                                ),
                              ),
                          ],
                        ),
                      ),
                      if (_filters.count > 0) ...[
                        const SizedBox(height: 10),
                        Wrap(
                          spacing: 6,
                          runSpacing: 6,
                          crossAxisAlignment: WrapCrossAlignment.center,
                          children: [
                            if (_filters.players > 0)
                              InputChip(
                                label: Text(
                                  '${_filters.players} ${_filters.players == 1 ? 'player' : 'players'}',
                                ),
                                onDeleted: () => setState(
                                  () =>
                                      _filters = _filters.copyWith(players: 0),
                                ),
                                deleteButtonTooltipMessage:
                                    'Remove players filter',
                                visualDensity: VisualDensity.compact,
                              ),
                            if (_filters.maxPlaytime > 0)
                              InputChip(
                                label: Text('≤ ${_filters.maxPlaytime} min'),
                                onDeleted: () => setState(
                                  () => _filters = _filters.copyWith(
                                    maxPlaytime: 0,
                                  ),
                                ),
                                deleteButtonTooltipMessage:
                                    'Remove playtime filter',
                                visualDensity: VisualDensity.compact,
                              ),
                            if (_filters.minWeight > 0 ||
                                _filters.maxWeight > 0)
                              InputChip(
                                label: Text(_filters.weightLabel),
                                onDeleted: () => setState(
                                  () => _filters = _filters.copyWith(
                                    minWeight: 0,
                                    maxWeight: 0,
                                  ),
                                ),
                                deleteButtonTooltipMessage:
                                    'Remove weight filter',
                                visualDensity: VisualDensity.compact,
                              ),
                            if (_filters.category.isNotEmpty)
                              InputChip(
                                label: Text(_filters.category),
                                onDeleted: () => setState(
                                  () => _filters = _filters.copyWith(
                                    category: '',
                                  ),
                                ),
                                deleteButtonTooltipMessage:
                                    'Remove category filter',
                                visualDensity: VisualDensity.compact,
                              ),
                            if (_filters.mechanic.isNotEmpty)
                              InputChip(
                                label: Text(_filters.mechanic),
                                onDeleted: () => setState(
                                  () => _filters = _filters.copyWith(
                                    mechanic: '',
                                  ),
                                ),
                                deleteButtonTooltipMessage:
                                    'Remove mechanic filter',
                                visualDensity: VisualDensity.compact,
                              ),
                            TextButton(
                              onPressed: () => setState(
                                () => _filters = const _ShelfFilters(),
                              ),
                              style: TextButton.styleFrom(
                                visualDensity: VisualDensity.compact,
                                padding: const EdgeInsets.symmetric(
                                  horizontal: 8,
                                ),
                              ),
                              child: const Text('Clear filters'),
                            ),
                          ],
                        ),
                      ],
                      const SizedBox(height: 10),
                      Row(
                        children: [
                          Expanded(
                            child: Text(
                              games.value == null
                                  ? 'Loading the shelf…'
                                  : '${games.value!.total} ${games.value!.total == 1 ? 'game' : 'games'}${query.hasFilters ? ' matching' : ''}',
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: Theme.of(context).textTheme.labelMedium
                                  ?.copyWith(color: scheme.onSurfaceVariant),
                            ),
                          ),
                          TextButton.icon(
                            onPressed: _openFilters,
                            style: TextButton.styleFrom(
                              padding: const EdgeInsets.symmetric(
                                horizontal: 8,
                              ),
                              visualDensity: VisualDensity.compact,
                            ),
                            icon: const Icon(Icons.tune, size: 17),
                            label: Text(
                              _filters.count > 0
                                  ? 'Filters (${_filters.count})'
                                  : 'Filters',
                            ),
                          ),
                          PopupMenuButton<String>(
                            initialValue: _sort,
                            tooltip: 'Sort games',
                            onSelected: (value) =>
                                setState(() => _sort = value),
                            itemBuilder: (_) => [
                              for (final entry in _sortOptions.entries)
                                PopupMenuItem(
                                  value: entry.key,
                                  child: Text(entry.value),
                                ),
                            ],
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Text(
                                  'Sort',
                                  style: Theme.of(context)
                                      .textTheme
                                      .labelMedium,
                                ),
                                const SizedBox(width: 2),
                                const Icon(Icons.expand_more, size: 17),
                              ],
                            ),
                          ),
                        ],
                      ),
                      if (games.value?.items.isNotEmpty ?? false) ...[
                        const SizedBox(height: 6),
                        Align(
                          alignment: Alignment.centerLeft,
                          child: OutlinedButton.icon(
                            onPressed: () =>
                                _pickForTonight(games.value!.items),
                            style: OutlinedButton.styleFrom(
                              minimumSize: const Size(0, 36),
                              visualDensity: VisualDensity.compact,
                              padding: const EdgeInsets.symmetric(
                                horizontal: 12,
                              ),
                            ),
                            icon: const Icon(Icons.shuffle, size: 16),
                            label: const Text('Pick for tonight'),
                          ),
                        ),
                      ],
                      const SizedBox(height: 10),
                    ],
                  ),
                ),
              ),
              ...switch (games) {
                AsyncData(:final value) when value.items.isEmpty => [
                  SliverPadding(
                    padding: const EdgeInsets.fromLTRB(20, 10, 20, 28),
                    sliver: SliverToBoxAdapter(
                      child: EmptyState(
                        title: query.hasFilters
                            ? 'No games fit that combination'
                            : 'Nothing here yet',
                        message: query.hasFilters
                            ? 'Try loosening a filter, or clear the search and browse the whole shelf.'
                            : 'Sync your BoardGameGeek collection on the web, then pull to refresh.',
                        icon: Icons.search_off,
                        actionLabel: query.hasFilters ? 'Clear filters' : null,
                        onAction: () {
                          _search.clear();
                          setState(() {
                            _query = '';
                            _status = '';
                            _sort = 'name';
                            _filters = const _ShelfFilters();
                          });
                        },
                      ),
                    ),
                  ),
                ],
                AsyncData(:final value) => [
                  SliverPadding(
                    padding: const EdgeInsets.fromLTRB(20, 6, 20, 32),
                    sliver: SliverLayoutBuilder(
                      builder: (context, constraints) {
                        final width = constraints.crossAxisExtent;
                        final columns = width > 900
                            ? 5
                            : (width > 700 ? 4 : (width > 440 ? 3 : 2));
                        return SliverGrid(
                          gridDelegate:
                              SliverGridDelegateWithFixedCrossAxisCount(
                                crossAxisCount: columns,
                                crossAxisSpacing: 14,
                                mainAxisSpacing: 20,
                                childAspectRatio: columns >= 4 ? .56 : .55,
                              ),
                          delegate: SliverChildBuilderDelegate((
                            context,
                            index,
                          ) {
                            final game = value.items[index];
                            return GameCard(
                              game: game,
                              onTap: () => Navigator.of(context).push(
                                MaterialPageRoute(
                                  builder: (_) => GameDetailScreen(
                                    gameId: game.id,
                                    initial: game,
                                  ),
                                ),
                              ),
                            );
                          }, childCount: value.items.length),
                        );
                      },
                    ),
                  ),
                ],
                AsyncError(:final error) => [
                  SliverPadding(
                    padding: const EdgeInsets.all(20),
                    sliver: SliverToBoxAdapter(
                      child: ErrorView(
                        message: '$error',
                        onRetry: () => ref.invalidate(gamesProvider(query)),
                      ),
                    ),
                  ),
                ],
                _ => [
                  SliverPadding(
                    padding: const EdgeInsets.fromLTRB(20, 20, 20, 32),
                    sliver: SliverToBoxAdapter(
                      child: GridView.builder(
                        shrinkWrap: true,
                        physics: const NeverScrollableScrollPhysics(),
                        itemCount: 6,
                        gridDelegate:
                            const SliverGridDelegateWithFixedCrossAxisCount(
                              crossAxisCount: 2,
                              crossAxisSpacing: 14,
                              mainAxisSpacing: 20,
                              childAspectRatio: .55,
                            ),
                        itemBuilder: (_, _) => Column(
                          children: [
                            Expanded(
                              child: Container(
                                decoration: BoxDecoration(
                                  color: scheme.surfaceContainerHigh,
                                  borderRadius: BorderRadius.circular(16),
                                ),
                              ),
                            ),
                            const SizedBox(height: 10),
                            Container(
                              height: 12,
                              color: scheme.surfaceContainerHigh,
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                ],
              },
            ],
          ),
        ),
      ),
    );
  }
}

class _Header extends StatelessWidget {
  const _Header({
    required this.stats,
    required this.initials,
    required this.name,
    required this.onScan,
    required this.onLogPlay,
  });

  final Stats? stats;
  final String initials;
  final String name;
  final VoidCallback onScan;
  final VoidCallback onLogPlay;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final owned = stats?.shelf.owned ?? 0;
    final unplayed = stats?.shelf.unplayed ?? 0;
    final thisYear = stats?.shelf.playsThisYear ?? 0;
    return Padding(
      padding: const EdgeInsets.fromLTRB(20, 14, 20, 10),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              const ShelfLogo(size: 36),
              const SizedBox(width: 10),
              Expanded(
                child: Padding(
                  padding: const EdgeInsets.only(right: 8),
                  child: Text(
                    'The Shelf',
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontFamily: 'Newsreader',
                      fontSize: 22,
                      fontWeight: FontWeight.w600,
                      color: scheme.onSurface,
                    ),
                  ),
                ),
              ),
              IconButton.filledTonal(
                onPressed: onScan,
                tooltip: 'Scan a game or shelf label',
                icon: const Icon(Icons.qr_code_scanner, size: 20),
              ),
              const SizedBox(width: 6),
              IconButton.filledTonal(
                onPressed: onLogPlay,
                tooltip: 'Log a play',
                icon: const Icon(Icons.casino_outlined, size: 20),
              ),
              const SizedBox(width: 6),
              Container(
                width: 36,
                height: 36,
                decoration: BoxDecoration(
                  color: scheme.primaryContainer,
                  shape: BoxShape.circle,
                  border: Border.all(color: scheme.outlineVariant),
                ),
                alignment: Alignment.center,
                child: Text(
                  initials,
                  style: Theme.of(context).textTheme.labelMedium?.copyWith(
                    color: scheme.primary,
                    fontWeight: FontWeight.w700,
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 26),
          Eyebrow('${greeting()}, ${name.split(' ').first}'),
          const SizedBox(height: 6),
          Row(
            crossAxisAlignment: CrossAxisAlignment.end,
            children: [
              Text(
                'Your shelf',
                style: TextStyle(
                  fontFamily: 'Newsreader',
                  fontSize: 42,
                  height: 1,
                  letterSpacing: -.8,
                  fontWeight: FontWeight.w500,
                  color: scheme.onSurface,
                ),
              ),
              Padding(
                padding: const EdgeInsets.only(bottom: 4, left: 2),
                child: Text(
                  '.',
                  style: TextStyle(
                    fontFamily: 'Newsreader',
                    fontSize: 42,
                    height: 1,
                    color: scheme.secondary,
                    fontWeight: FontWeight.w600,
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),
          Text(
            stats == null
                ? 'A quiet home for the games you own.'
                : '$owned games, $unplayed ${unplayed == 1 ? 'is' : 'are'} still waiting for their first play.',
            style: Theme.of(context).textTheme.bodyMedium
                ?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
          ),
          const SizedBox(height: 20),
          Container(
            padding: const EdgeInsets.symmetric(vertical: 14),
            decoration: BoxDecoration(
              border: Border(
                top: BorderSide(color: scheme.outlineVariant),
                bottom: BorderSide(color: scheme.outlineVariant),
              ),
            ),
            child: Row(
              children: [
                _Stat(label: 'Owned', value: '$owned'),
                _Stat(
                  label: 'Unplayed',
                  value: '$unplayed',
                  accent: ShelfColors.brass,
                ),
                _Stat(label: 'This year', value: '$thisYear'),
                _Stat(
                  label: 'Wishlist',
                  value: '${stats?.shelf.wishlist ?? 0}',
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _Stat extends StatelessWidget {
  const _Stat({required this.label, required this.value, this.accent});

  final String label;
  final String value;
  final Color? accent;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Expanded(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            value,
            style: TextStyle(
              fontFamily: 'Newsreader',
              fontSize: 28,
              height: 1,
              fontWeight: FontWeight.w500,
              color: accent ?? scheme.onSurface,
              fontFeatures: const [FontFeature.tabularFigures()],
            ),
          ),
          const SizedBox(height: 4),
          Text(
            label.toUpperCase(),
            style: Theme.of(context).textTheme.labelSmall?.copyWith(
              fontSize: 9,
              letterSpacing: 1.1,
              color: scheme.onSurfaceVariant,
            ),
          ),
        ],
      ),
    );
  }
}

const _sortOptions = <String, String>{
  'name': 'A–Z',
  'added': 'Recently added',
  'plays': 'Most played',
  'rating': 'My rating',
  'bgg_rating': 'BGG rating',
  'weight': 'Lightest first',
  'weight_desc': 'Heaviest first',
  'cost_play': 'Cost per play',
  'cost_hour': 'Cost per hour',
  'year': 'Newest release',
};

class _ShelfFilters {
  const _ShelfFilters({
    this.players = 0,
    this.maxPlaytime = 0,
    this.minWeight = 0,
    this.maxWeight = 0,
    this.category = '',
    this.mechanic = '',
  });

  final int players;
  final int maxPlaytime;
  final double minWeight;
  final double maxWeight;
  final String category;
  final String mechanic;

  _ShelfFilters copyWith({
    int? players,
    int? maxPlaytime,
    double? minWeight,
    double? maxWeight,
    String? category,
    String? mechanic,
  }) => _ShelfFilters(
    players: players ?? this.players,
    maxPlaytime: maxPlaytime ?? this.maxPlaytime,
    minWeight: minWeight ?? this.minWeight,
    maxWeight: maxWeight ?? this.maxWeight,
    category: category ?? this.category,
    mechanic: mechanic ?? this.mechanic,
  );

  String get weightLabel {
    if (minWeight > 0 && maxWeight > 0) {
      return 'Weight ${minWeight.toStringAsFixed(1)}–${maxWeight.toStringAsFixed(1)}';
    }
    if (minWeight > 0) return 'Weight ≥ ${minWeight.toStringAsFixed(1)}';
    return 'Weight ≤ ${maxWeight.toStringAsFixed(1)}';
  }

  int get count => [
    players > 0,
    maxPlaytime > 0,
    minWeight > 0,
    maxWeight > 0,
    category.trim().isNotEmpty,
    mechanic.trim().isNotEmpty,
  ].where((active) => active).length;
}

class _FilterSheet extends StatefulWidget {
  const _FilterSheet({required this.initial});

  final _ShelfFilters initial;

  @override
  State<_FilterSheet> createState() => _FilterSheetState();
}

class _FilterSheetState extends State<_FilterSheet> {
  late final TextEditingController _players;
  late final TextEditingController _maxTime;
  late final TextEditingController _minWeight;
  late final TextEditingController _maxWeight;
  late final TextEditingController _category;
  late final TextEditingController _mechanic;

  @override
  void initState() {
    super.initState();
    final initial = widget.initial;
    _players = TextEditingController(
      text: initial.players > 0 ? '${initial.players}' : '',
    );
    _maxTime = TextEditingController(
      text: initial.maxPlaytime > 0 ? '${initial.maxPlaytime}' : '',
    );
    _minWeight = TextEditingController(
      text: initial.minWeight > 0 ? initial.minWeight.toStringAsFixed(1) : '',
    );
    _maxWeight = TextEditingController(
      text: initial.maxWeight > 0 ? initial.maxWeight.toStringAsFixed(1) : '',
    );
    _category = TextEditingController(text: initial.category);
    _mechanic = TextEditingController(text: initial.mechanic);
  }

  @override
  void dispose() {
    _players.dispose();
    _maxTime.dispose();
    _minWeight.dispose();
    _maxWeight.dispose();
    _category.dispose();
    _mechanic.dispose();
    super.dispose();
  }

  int _parseInt(TextEditingController controller) =>
      int.tryParse(controller.text.trim()) ?? 0;

  double _parseWeight(TextEditingController controller) =>
      double.tryParse(controller.text.trim().replaceAll(',', '.')) ?? 0;

  int _boundedInt(int value, int min, int max) =>
      value <= 0 ? 0 : value.clamp(min, max).toInt();

  double _boundedWeight(double value) =>
      value <= 0 ? 0 : value.clamp(1, 5).toDouble();

  void _apply() {
    Navigator.of(context).pop(
      _ShelfFilters(
        players: _boundedInt(_parseInt(_players), 1, 20),
        maxPlaytime: _boundedInt(_parseInt(_maxTime), 5, 600),
        minWeight: _boundedWeight(_parseWeight(_minWeight)),
        maxWeight: _boundedWeight(_parseWeight(_maxWeight)),
        category: _category.text.trim(),
        mechanic: _mechanic.text.trim(),
      ),
    );
  }

  void _reset() => Navigator.of(context).pop(const _ShelfFilters());

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final textTheme = Theme.of(context).textTheme;
    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: SafeArea(
        top: false,
        child: SingleChildScrollView(
          padding: const EdgeInsets.fromLTRB(20, 18, 20, 20),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: [
              Text('Filter the shelf', style: textTheme.headlineSmall),
              const SizedBox(height: 4),
              Text(
                'Narrow by what fits tonight.',
                style: textTheme.bodySmall?.copyWith(
                  color: scheme.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 16),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      controller: _players,
                      keyboardType: TextInputType.number,
                      textInputAction: TextInputAction.next,
                      decoration: const InputDecoration(
                        labelText: 'Players',
                        hintText: 'Any',
                      ),
                    ),
                  ),
                  const SizedBox(width: 12),
                  Expanded(
                    child: TextField(
                      controller: _maxTime,
                      keyboardType: TextInputType.number,
                      textInputAction: TextInputAction.next,
                      decoration: const InputDecoration(
                        labelText: 'Max minutes',
                        hintText: 'Any',
                      ),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 12),
              Row(
                children: [
                  Expanded(
                    child: TextField(
                      controller: _minWeight,
                      keyboardType: const TextInputType.numberWithOptions(
                        decimal: true,
                      ),
                      textInputAction: TextInputAction.next,
                      decoration: const InputDecoration(
                        labelText: 'Weight from',
                        hintText: '1.0',
                      ),
                    ),
                  ),
                  const SizedBox(width: 12),
                  Expanded(
                    child: TextField(
                      controller: _maxWeight,
                      keyboardType: const TextInputType.numberWithOptions(
                        decimal: true,
                      ),
                      textInputAction: TextInputAction.next,
                      decoration: const InputDecoration(
                        labelText: 'Weight to',
                        hintText: '5.0',
                      ),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 12),
              TextField(
                controller: _category,
                textInputAction: TextInputAction.next,
                decoration: const InputDecoration(
                  labelText: 'Category',
                  hintText: 'Any category',
                ),
              ),
              const SizedBox(height: 12),
              TextField(
                controller: _mechanic,
                textInputAction: TextInputAction.done,
                onSubmitted: (_) => _apply(),
                decoration: const InputDecoration(
                  labelText: 'Mechanic',
                  hintText: 'Any mechanic',
                ),
              ),
              const SizedBox(height: 8),
              Text(
                'Category and mechanic match their exact BGG names.',
                style: textTheme.bodySmall?.copyWith(
                  color: scheme.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 16),
              Row(
                children: [
                  TextButton(onPressed: _reset, child: const Text('Reset')),
                  const Spacer(),
                  FilledButton(
                    onPressed: _apply,
                    child: const Text('Apply filters'),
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

class _TonightPickSheet extends StatelessWidget {
  const _TonightPickSheet({required this.game, required this.total});

  final Game game;
  final int total;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final meta = [
      if (game.playerLabel.isNotEmpty) game.playerLabel,
      if (game.timeLabel.isNotEmpty) game.timeLabel,
      if (game.weightLabel.isNotEmpty) game.weightLabel,
    ].join(' · ');
    return SafeArea(
      top: false,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(20, 18, 20, 20),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                const Eyebrow("Tonight's pick"),
                const Spacer(),
                IconButton(
                  onPressed: () => Navigator.pop(context, 'shuffle'),
                  tooltip: 'Pick another',
                  icon: const Icon(Icons.shuffle, size: 18),
                ),
                IconButton(
                  onPressed: () => Navigator.pop(context),
                  tooltip: 'Close',
                  icon: const Icon(Icons.close),
                ),
              ],
            ),
            const SizedBox(height: 4),
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                SizedBox(
                  width: 104,
                  child: GameCover(
                    imageUrl: game.imageUrl,
                    name: game.name,
                    radius: 12,
                  ),
                ),
                const SizedBox(width: 16),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        game.name,
                        style: Theme.of(context).textTheme.headlineSmall,
                      ),
                      if (meta.isNotEmpty) ...[
                        const SizedBox(height: 6),
                        Text(
                          meta,
                          style: Theme.of(context).textTheme.bodySmall
                              ?.copyWith(color: scheme.onSurfaceVariant),
                        ),
                      ],
                      const SizedBox(height: 8),
                      Text(
                        'Picked at random from $total owned ${total == 1 ? 'game' : 'games'} in this view.',
                        style: Theme.of(context).textTheme.labelSmall
                            ?.copyWith(color: scheme.onSurfaceVariant),
                      ),
                    ],
                  ),
                ),
              ],
            ),
            const SizedBox(height: 20),
            Row(
              children: [
                Expanded(
                  child: OutlinedButton(
                    onPressed: () => Navigator.pop(context, 'open'),
                    child: const Text('Open game'),
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: FilledButton.icon(
                    onPressed: () => Navigator.pop(context, 'play'),
                    icon: const Icon(Icons.casino_outlined, size: 18),
                    label: const Text('Log a play'),
                  ),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
