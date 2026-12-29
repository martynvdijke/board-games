import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/providers.dart';
import 'package:shelf/src/screens/player_profile_screen.dart';
import 'package:shelf/src/screens/players_screen.dart';
import 'package:shelf/src/theme/shelf_theme.dart';

import 'player_test_support.dart';

Future<void> _pumpScreen(
  WidgetTester tester, {
  required FakePlayersApi api,
  required Widget home,
  ThemeData? theme,
}) async {
  tester.view.physicalSize = const Size(430, 932);
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  await tester.pumpWidget(
    ProviderScope(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
      child: MaterialApp(theme: theme ?? ShelfTheme.light(), home: home),
    ),
  );
  await tester.pumpAndSettle();
}

Future<void> _scrollTo(WidgetTester tester, Finder finder) async {
  await tester.scrollUntilVisible(
    finder,
    260,
    scrollable: find.byType(Scrollable).first,
  );
  await tester.pumpAndSettle();
}

void main() {
  group('PlayersScreen', () {
    testWidgets('lists, searches, clears and opens a profile', (tester) async {
      final api = FakePlayersApi(
        summaries: [
          playerSummaryJson(
            id: 7,
            name: 'Thomas',
            plays: 12,
            wins: 5,
            lastPlayedAt: '2026-10-20',
            aliases: ['Thomas', 'Tom'],
          ),
          playerSummaryJson(id: 9, name: 'Sam', plays: 3, wins: 1),
        ],
        profiles: [
          playerProfileJson(
            id: 7,
            name: 'Thomas',
            aliases: ['Thomas', 'Tom'],
            totalPlays: 12,
            wins: 5,
            firstPlays: 2,
            lastPlayedAt: '2026-10-20',
            preferredWeight: 'Medium',
          ),
        ],
      );
      await _pumpScreen(tester, api: api, home: const PlayersScreen());

      expect(find.text('Players'), findsOneWidget);
      expect(find.text('Everyone at the table.'), findsOneWidget);
      expect(find.text('Thomas'), findsOneWidget);
      expect(find.text('Sam'), findsOneWidget);
      expect(find.textContaining('12 plays · 5 wins'), findsOneWidget);
      expect(find.text('Also known as Tom'), findsOneWidget);

      await tester.enterText(find.byType(TextField), 'sam');
      await tester.pump(const Duration(milliseconds: 320));
      await tester.pumpAndSettle();
      expect(find.text('Sam'), findsOneWidget);
      expect(find.text('Thomas'), findsNothing);
      expect(
        api.requests
            .where((uri) => uri.path == '/api/v1/players')
            .last
            .queryParameters['q'],
        'sam',
      );

      await tester.tap(find.byTooltip('Clear search'));
      await tester.pump(const Duration(milliseconds: 320));
      await tester.pumpAndSettle();
      expect(find.text('Thomas'), findsOneWidget);

      await tester.tap(find.text('Thomas'));
      await tester.pumpAndSettle();
      expect(find.text('Player profile'), findsOneWidget);
      expect(find.text('Also known as Tom'), findsOneWidget);
    });

    testWidgets('shows empty history and empty search states', (tester) async {
      final api = FakePlayersApi();
      await _pumpScreen(tester, api: api, home: const PlayersScreen());

      expect(find.text('No players yet'), findsOneWidget);
      expect(
        find.textContaining("Log a play with a player's name"),
        findsOneWidget,
      );
    });

    testWidgets('shows an error and retries', (tester) async {
      final api = FakePlayersApi(
        summaries: [playerSummaryJson(id: 1, name: 'Alex', plays: 2)],
      )..failPlayers = true;
      await _pumpScreen(tester, api: api, home: const PlayersScreen());

      expect(find.text('Something slipped'), findsOneWidget);
      expect(find.text('Try again'), findsOneWidget);

      api.failPlayers = false;
      await tester.tap(find.text('Try again'));
      await tester.pumpAndSettle();
      expect(find.text('Alex'), findsOneWidget);
    });
  });

  group('PlayerProfileScreen', () {
    testWidgets('shows full statistics when rates are available', (
      tester,
    ) async {
      final api = FakePlayersApi(
        profiles: [
          playerProfileJson(
            id: 7,
            name: 'Thomas',
            aliases: ['Thomas', 'Tom'],
            totalPlays: 6,
            wins: 4,
            firstPlays: 2,
            lastPlayedAt: '2026-10-20',
            preferredWeight: 'Medium',
            perGame: [
              {
                'game_id': 3,
                'game_name': 'Wingspan',
                'plays': 4,
                'wins': 3,
                'win_rate': 0.75,
              },
              {
                'game_id': 5,
                'game_name': 'Catan',
                'plays': 2,
                'wins': 1,
                'win_rate': 0.5,
              },
            ],
            headToHead: [
              {
                'player_id': 9,
                'name': 'Sam',
                'shared_plays': 3,
                'wins': 2,
                'opponent_wins': 1,
              },
            ],
            recentPlays: [
              {
                'play_id': 'p1',
                'game_id': 3,
                'game_name': 'Wingspan',
                'name': 'Tom',
                'played_at': '2026-10-20',
                'won': true,
              },
            ],
          ),
        ],
      );
      await _pumpScreen(
        tester,
        api: api,
        home: const PlayerProfileScreen(playerId: 7),
      );

      expect(find.text('Player profile'), findsOneWidget);
      expect(find.text('Thomas'), findsWidgets);
      expect(find.text('Also known as Tom'), findsOneWidget);
      expect(find.text('Prefers Medium'), findsOneWidget);
      expect(find.text('Last played 20 Oct 2026'), findsOneWidget);
      expect(find.text('WIN RATE'), findsOneWidget);
      expect(find.text('67%'), findsOneWidget);
      expect(find.byKey(const ValueKey('more-plays-needed')), findsNothing);
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('profile-stat-first-plays')),
          matching: find.text('2'),
        ),
        findsOneWidget,
      );

      expect(find.textContaining('Wingspan'), findsWidgets);
      expect(find.text('20 Oct 2026 · as Tom · Won'), findsOneWidget);
      await _scrollTo(tester, find.text('By game'));
      expect(find.text('4 plays · 3 wins'), findsOneWidget);
      expect(find.text('75%'), findsOneWidget);
      expect(find.text('50%'), findsOneWidget);

      await _scrollTo(tester, find.text('Head-to-head'));
      expect(find.text('Sam'), findsOneWidget);
      expect(find.text('2 – 1'), findsOneWidget);
      expect(find.textContaining('3 shared plays together'), findsOneWidget);
    });

    testWidgets('hides rates and explains why below three plays', (
      tester,
    ) async {
      final api = FakePlayersApi(
        profiles: [
          playerProfileJson(
            id: 8,
            name: 'Sam',
            totalPlays: 2,
            wins: 1,
            firstPlays: 1,
            lastPlayedAt: '2026-10-10',
            preferredWeight: 'Light',
            perGame: [
              {
                'game_id': 3,
                'game_name': 'Wingspan',
                'plays': 2,
                'wins': 1,
                'win_rate': 0.5,
              },
            ],
            recentPlays: [
              {
                'play_id': 'p1',
                'game_id': 3,
                'game_name': 'Wingspan',
                'name': 'Sam',
                'played_at': '2026-10-10',
                'won': true,
              },
            ],
          ),
        ],
      );
      await _pumpScreen(
        tester,
        api: api,
        home: const PlayerProfileScreen(playerId: 8),
        theme: ShelfTheme.dark(),
      );

      expect(find.text('Sam'), findsWidgets);
      expect(find.text('More plays needed'), findsOneWidget);
      expect(
        find.textContaining('Win rates appear after three plays'),
        findsOneWidget,
      );
      expect(find.text('Prefers Light'), findsOneWidget);
      expect(find.text('Last played 10 Oct 2026'), findsOneWidget);
      expect(find.text('WIN RATE'), findsNothing);
      expect(find.textContaining('%'), findsNothing);
      expect(
        find.descendant(
          of: find.byKey(const ValueKey('profile-stat-first-plays')),
          matching: find.text('1'),
        ),
        findsOneWidget,
      );

      await _scrollTo(tester, find.text('By game'));
      expect(find.textContaining('Wingspan'), findsWidgets);
      expect(find.text('2 plays · 1 win'), findsOneWidget);
      expect(find.textContaining('%'), findsNothing);
      expect(find.textContaining('win rate'), findsNothing);
    });

    testWidgets('shows a calm not-found state for missing players', (
      tester,
    ) async {
      final api = FakePlayersApi();
      await _pumpScreen(
        tester,
        api: api,
        home: const PlayerProfileScreen(playerId: 404),
      );

      expect(find.text('Player not found'), findsOneWidget);
      expect(find.textContaining('may have been merged'), findsOneWidget);
    });

    testWidgets('shows an error and retries', (tester) async {
      final api = FakePlayersApi(
        profiles: [playerProfileJson(id: 7, name: 'Thomas', totalPlays: 1)],
      )..failProfile = true;
      await _pumpScreen(
        tester,
        api: api,
        home: const PlayerProfileScreen(playerId: 7),
      );

      expect(find.text('Something slipped'), findsOneWidget);
      api.failProfile = false;
      await tester.tap(find.text('Try again'));
      await tester.pumpAndSettle();
      expect(find.text('Thomas'), findsWidgets);
    });
  });
}
