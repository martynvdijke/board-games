import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/api_exception.dart';
import '../api/models.dart';
import '../providers.dart';
import '../telemetry/telemetry.dart';
import '../theme/tokens.dart';
import '../utils.dart';
import '../widgets/common.dart';
import 'game_detail_screen.dart';

class PlayerProfileScreen extends ConsumerStatefulWidget {
  const PlayerProfileScreen({super.key, required this.playerId});

  final int playerId;

  @override
  ConsumerState<PlayerProfileScreen> createState() =>
      _PlayerProfileScreenState();
}

class _PlayerProfileScreenState extends ConsumerState<PlayerProfileScreen> {
  @override
  void initState() {
    super.initState();
    Telemetry.instance.screen('player_profile');
  }

  Future<void> _refresh() async {
    try {
      ref.invalidate(playerProfileProvider(widget.playerId));
      await ref.read(playerProfileProvider(widget.playerId).future);
    } catch (_) {}
  }

  @override
  Widget build(BuildContext context) {
    final profile = ref.watch(playerProfileProvider(widget.playerId));
    return Scaffold(
      appBar: AppBar(
        leading: IconButton(
          icon: const Icon(Icons.arrow_back),
          tooltip: 'Back to players',
          onPressed: () => Navigator.of(context).maybePop(),
        ),
        title: const Text('Player profile'),
      ),
      body: SafeArea(
        top: false,
        child: RefreshIndicator(
          onRefresh: _refresh,
          child: switch (profile) {
            AsyncData(:final value) => _ProfileBody(profile: value),
            AsyncError(:final error) => ListView(
              physics: const AlwaysScrollableScrollPhysics(),
              padding: const EdgeInsets.fromLTRB(20, 24, 20, 40),
              children: [
                if (error is ApiException && error.statusCode == 404)
                  const EmptyState(
                    title: 'Player not found',
                    message: 'This player may have been merged, or belongs to another account.',
                    icon: Icons.person_off_outlined,
                  )
                else
                  ErrorView(
                    message: '$error',
                    onRetry: () =>
                        ref.invalidate(playerProfileProvider(widget.playerId)),
                  ),
              ],
            ),
            _ => ListView(
              physics: const AlwaysScrollableScrollPhysics(),
              children: const [
                SizedBox(
                  height: 260,
                  child: Center(
                    child: CircularProgressIndicator(strokeWidth: 2),
                  ),
                ),
              ],
            ),
          },
        ),
      ),
    );
  }
}

class _ProfileBody extends StatelessWidget {
  const _ProfileBody({required this.profile});

  final PlayerProfile profile;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final aliases = profile.otherAliases;
    return ListView(
      physics: const AlwaysScrollableScrollPhysics(),
      padding: const EdgeInsets.fromLTRB(20, 8, 20, 40),
      children: [
        const Eyebrow('PLAYER PROFILE'),
        const SizedBox(height: 8),
        Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            PlayerAvatar(profile.name, size: 56),
            const SizedBox(width: 14),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    profile.name.isEmpty ? 'Player' : profile.name,
                    style: TextStyle(
                      fontFamily: 'Newsreader',
                      fontSize: 34,
                      height: 1.05,
                      letterSpacing: -0.7,
                      fontWeight: FontWeight.w500,
                      color: scheme.onSurface,
                    ),
                  ),
                  if (aliases.isNotEmpty) ...[
                    const SizedBox(height: 6),
                    Text(
                      'Also known as ${aliases.join(', ')}',
                      maxLines: 3,
                      overflow: TextOverflow.ellipsis,
                      style: Theme.of(context).textTheme.bodySmall
                          ?.copyWith(color: scheme.onSurfaceVariant),
                    ),
                  ],
                ],
              ),
            ),
          ],
        ),
        const SizedBox(height: 16),
        Wrap(
          spacing: 6,
          runSpacing: 6,
          children: [
            if (profile.preferredWeight.isNotEmpty)
              MetaChip(
                'Prefers ${profile.preferredWeight}',
                icon: Icons.balance_outlined,
              ),
            MetaChip(
              profile.lastPlayedAt.isEmpty
                  ? 'No plays yet'
                  : 'Last played ${shortDateLabel(profile.lastPlayedAt)}',
              icon: Icons.event_outlined,
            ),
          ],
        ),
        const SizedBox(height: 18),
        Row(
          children: [
            Expanded(
              child: _ProfileStat(
                label: 'Plays',
                value: '${profile.totalPlays}',
              ),
            ),
            const SizedBox(width: 10),
            Expanded(
              child: _ProfileStat(label: 'Wins', value: '${profile.wins}'),
            ),
            const SizedBox(width: 10),
            Expanded(
              child: _ProfileStat(
                label: 'First plays',
                value: '${profile.firstPlays}',
              ),
            ),
          ],
        ),
        const SizedBox(height: 12),
        if (profile.showRates)
          _WinRateCard(profile: profile)
        else
          const _MorePlaysNote(),
        const SizedBox(height: 26),
        const SectionHeader(title: 'Recent plays'),
        const SizedBox(height: 10),
        if (profile.recentPlays.isEmpty)
          const _CalmEmpty(text: 'No plays on record yet.')
        else
          ...profile.recentPlays.map(
            (play) => Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: _RecentPlayCard(profile: profile, play: play),
            ),
          ),
        const SizedBox(height: 18),
        const SectionHeader(title: 'By game'),
        const SizedBox(height: 10),
        if (profile.perGame.isEmpty)
          const _CalmEmpty(text: 'No games on record yet.')
        else
          ...profile.perGame.map(
            (stat) => Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: _GameStatRow(stat: stat, showRates: profile.showRates),
            ),
          ),
        const SizedBox(height: 18),
        const SectionHeader(title: 'Head-to-head'),
        const SizedBox(height: 10),
        if (profile.headToHead.isEmpty)
          const _CalmEmpty(
            text: 'No shared plays with another saved player yet.',
          )
        else
          ...profile.headToHead.map(
            (record) => Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: _HeadToHeadRow(profile: profile, record: record),
            ),
          ),
      ],
    );
  }
}

class _ProfileStat extends StatelessWidget {
  const _ProfileStat({required this.label, required this.value});

  final String label;
  final String value;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      key: ValueKey('profile-stat-${label.toLowerCase().replaceAll(' ', '-')}'),
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            label.toUpperCase(),
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: Theme.of(context).textTheme.labelSmall
                ?.copyWith(color: scheme.onSurfaceVariant, letterSpacing: 1.2),
          ),
          const SizedBox(height: 6),
          FittedBox(
            fit: BoxFit.scaleDown,
            alignment: Alignment.centerLeft,
            child: Text(
              value,
              style: Theme.of(context).textTheme.headlineMedium?.copyWith(
                fontFamily: 'Newsreader',
                fontFeatures: const [FontFeature.tabularFigures()],
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _WinRateCard extends StatelessWidget {
  const _WinRateCard({required this.profile});

  final PlayerProfile profile;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final rate = profile.winRate.clamp(0.0, 1.0).toDouble();
    return Container(
      padding: const EdgeInsets.all(18),
      decoration: BoxDecoration(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Eyebrow('Win rate'),
          const SizedBox(height: 8),
          Row(
            crossAxisAlignment: CrossAxisAlignment.end,
            children: [
              Flexible(
                child: FittedBox(
                  fit: BoxFit.scaleDown,
                  alignment: Alignment.centerLeft,
                  child: Text(
                    percentLabel(profile.winRate),
                    style: Theme.of(context).textTheme.displaySmall?.copyWith(
                      fontFamily: 'Newsreader',
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                ),
              ),
              const SizedBox(width: 10),
              Padding(
                padding: const EdgeInsets.only(bottom: 5),
                child: Text(
                  '${profile.wins} of ${profile.playsLabel} won',
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              ),
            ],
          ),
          const SizedBox(height: 12),
          ClipRRect(
            borderRadius: BorderRadius.circular(4),
            child: LinearProgressIndicator(
              value: rate,
              minHeight: 8,
              backgroundColor: scheme.surfaceContainerHighest,
            ),
          ),
        ],
      ),
    );
  }
}

class _MorePlaysNote extends StatelessWidget {
  const _MorePlaysNote();

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      key: const ValueKey('more-plays-needed'),
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: ShelfColors.brass.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(18),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Icon(
            Icons.hourglass_bottom,
            color: ShelfColors.brass,
            size: 20,
          ),
          const SizedBox(width: 12),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  'More plays needed',
                  style: Theme.of(context).textTheme.titleMedium?.copyWith(
                    fontFamily: 'Newsreader',
                    fontWeight: FontWeight.w600,
                  ),
                ),
                const SizedBox(height: 4),
                Text(
                  'Win rates appear after three plays. For now, here are the counts and games.',
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _RecentPlayCard extends StatelessWidget {
  const _RecentPlayCard({required this.profile, required this.play});

  final PlayerProfile profile;
  final RecentPlay play;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final recordedDiffers =
        play.name.trim().isNotEmpty &&
        play.name.trim().toLowerCase() != profile.name.trim().toLowerCase();
    final meta = [
      play.whenLabel,
      if (recordedDiffers) 'as ${play.name}',
      if (play.won) 'Won',
    ].where((part) => part.isNotEmpty).join(' · ');
    return Material(
      color: scheme.surface,
      borderRadius: BorderRadius.circular(14),
      child: InkWell(
        borderRadius: BorderRadius.circular(14),
        onTap: () => Navigator.of(context).push(
          MaterialPageRoute(
            builder: (_) => GameDetailScreen(gameId: play.gameId),
          ),
        ),
        child: Container(
          padding: const EdgeInsets.all(12),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(14),
            border: Border.all(color: scheme.outlineVariant),
          ),
          child: Row(
            children: [
              Container(
                width: 38,
                height: 38,
                decoration: BoxDecoration(
                  color: scheme.primaryContainer,
                  borderRadius: BorderRadius.circular(12),
                ),
                alignment: Alignment.center,
                child: Icon(
                  Icons.casino_outlined,
                  color: scheme.primary,
                  size: 19,
                ),
              ),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      play.gameName.isEmpty ? 'A game' : play.gameName,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: Theme.of(context).textTheme.titleSmall,
                    ),
                    const SizedBox(height: 2),
                    Text(
                      meta,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: Theme.of(context).textTheme.bodySmall
                          ?.copyWith(color: scheme.onSurfaceVariant),
                    ),
                  ],
                ),
              ),
              if (play.won)
                Icon(
                  Icons.emoji_events,
                  size: 18,
                  color: scheme.secondary,
                  semanticLabel: 'Won',
                ),
              Icon(
                Icons.chevron_right,
                size: 18,
                color: scheme.onSurfaceVariant,
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _GameStatRow extends StatelessWidget {
  const _GameStatRow({required this.stat, required this.showRates});

  final GameStat stat;
  final bool showRates;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
      decoration: BoxDecoration(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  stat.gameName.isEmpty ? 'Unknown game' : stat.gameName,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: Theme.of(context).textTheme.bodyMedium,
                ),
                const SizedBox(height: 2),
                Text(
                  '${stat.playsLabel} · ${stat.winsLabel}',
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              ],
            ),
          ),
          if (showRates) ...[
            const SizedBox(width: 10),
            Column(
              crossAxisAlignment: CrossAxisAlignment.end,
              children: [
                Text(
                  percentLabel(stat.winRate),
                  style: Theme.of(context).textTheme.titleMedium?.copyWith(
                    fontFamily: 'Newsreader',
                    fontWeight: FontWeight.w600,
                  ),
                ),
                Text(
                  'win rate',
                  style: Theme.of(context).textTheme.labelSmall
                      ?.copyWith(color: scheme.onSurfaceVariant),
                ),
              ],
            ),
          ],
        ],
      ),
    );
  }
}

class _HeadToHeadRow extends StatelessWidget {
  const _HeadToHeadRow({required this.profile, required this.record});

  final PlayerProfile profile;
  final HeadToHead record;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final name = record.name.isEmpty ? 'Player' : record.name;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
      decoration: BoxDecoration(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Expanded(
                child: Text(
                  name,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: Theme.of(context).textTheme.bodyMedium,
                ),
              ),
              const SizedBox(width: 8),
              Text(
                '${record.wins} – ${record.opponentWins}',
                style: Theme.of(context).textTheme.titleMedium?.copyWith(
                  fontFamily: 'Newsreader',
                  fontWeight: FontWeight.w600,
                ),
              ),
            ],
          ),
          const SizedBox(height: 3),
          Text(
            '${record.sharedPlaysLabel} together · ${profile.name} won ${record.wins}, $name won ${record.opponentWins}',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: scheme.onSurfaceVariant),
          ),
        ],
      ),
    );
  }
}

class _CalmEmpty extends StatelessWidget {
  const _CalmEmpty({required this.text});

  final String text;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: scheme.surface,
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: scheme.outlineVariant),
      ),
      child: Text(
        text,
        style: Theme.of(context).textTheme.bodySmall
            ?.copyWith(color: scheme.onSurfaceVariant),
      ),
    );
  }
}
