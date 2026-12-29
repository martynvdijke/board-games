import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/api/models.dart';
import 'package:shelf/src/providers.dart';
import 'package:shelf/src/screens/play_form_screen.dart';
import 'package:shelf/src/theme/shelf_theme.dart';

import 'player_test_support.dart';

Future<void> _openPlayForm(WidgetTester tester, FakePlayersApi api) async {
  tester.view.physicalSize = const Size(430, 932);
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  final game = Game.fromJson(playerGameJson(id: 1, name: 'Wingspan'));
  await tester.pumpWidget(
    ProviderScope(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
      child: MaterialApp(
        theme: ShelfTheme.light(),
        home: Builder(
          builder: (context) => Scaffold(
            body: Center(
              child: FilledButton(
                onPressed: () => Navigator.of(context).push(
                  MaterialPageRoute(builder: (_) => PlayFormScreen(game: game)),
                ),
                child: const Text('Open form'),
              ),
            ),
          ),
        ),
      ),
    ),
  );
  await tester.tap(find.text('Open form'));
  await tester.pumpAndSettle();
}

Future<void> _savePlay(WidgetTester tester) async {
  final button = find.text('Log this play');
  await tester.scrollUntilVisible(
    button,
    300,
    scrollable: find.byType(Scrollable).first,
  );
  await tester.pumpAndSettle();
  await tester.tap(button);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets(
    'play form fetches suggestions, debounces, selects one and saves',
    (tester) async {
      final api = FakePlayersApi(
        summaries: [
          playerSummaryJson(
            id: 7,
            name: 'Thomas',
            plays: 4,
            wins: 2,
            aliases: ['Tom'],
          ),
          playerSummaryJson(id: 9, name: 'Sam', plays: 2, wins: 1),
        ],
      );
      await _openPlayForm(tester, api);
      final nameField = find.byKey(const ValueKey('player-name-0'));

      await tester.tap(nameField);
      await tester.pump();
      await tester.enterText(nameField, 't');
      await tester.pump(const Duration(milliseconds: 80));
      await tester.enterText(nameField, 'tho');
      await tester.pump(const Duration(milliseconds: 400));
      await tester.pumpAndSettle();

      final playerRequests = api.requests
          .where((uri) => uri.path == '/api/v1/players')
          .toList();
      expect(playerRequests, hasLength(1));
      expect(playerRequests.single.queryParameters['q'], 'tho');
      expect(playerRequests.single.queryParameters['limit'], '10');

      expect(find.text('Thomas'), findsOneWidget);
      expect(find.text('4 plays'), findsOneWidget);

      await tester.tap(find.text('Thomas'));
      await tester.pumpAndSettle();
      final field = tester.widget<TextField>(nameField);
      expect(field.controller?.text, 'Thomas');
      expect(find.text('4 plays'), findsNothing);

      await _savePlay(tester);

      expect(api.createdPlays, hasLength(1));
      final players = api.createdPlays.single['players'] as List;
      expect(players, hasLength(1));
      final player = (players.single as Map).cast<String, dynamic>();
      expect(player.keys.toSet(), {
        'name',
        'score',
        'is_winner',
        'is_first_play',
      });
      expect(player['name'], 'Thomas');
      expect(find.text('Open form'), findsOneWidget);
    },
  );

  testWidgets('free text still saves when history is empty', (tester) async {
    final api = FakePlayersApi();
    await _openPlayForm(tester, api);
    final nameField = find.byKey(const ValueKey('player-name-0'));

    await tester.enterText(nameField, 'Brand New');
    await tester.pump(const Duration(milliseconds: 260));
    await tester.pumpAndSettle();

    expect(find.text('Brand New'), findsOneWidget);
    expect(
      api.requests.where((uri) => uri.path == '/api/v1/players'),
      isNotEmpty,
    );

    await _savePlay(tester);

    final players = api.createdPlays.single['players'] as List;
    expect((players.single as Map)['name'], 'Brand New');
    expect(find.text('Open form'), findsOneWidget);
  });

  testWidgets('suggestion failures stay silent and free text saves', (
    tester,
  ) async {
    final api = FakePlayersApi(
      summaries: [playerSummaryJson(id: 1, name: 'Alex', plays: 5)],
    )..failPlayers = true;
    await _openPlayForm(tester, api);
    final nameField = find.byKey(const ValueKey('player-name-0'));

    await tester.enterText(nameField, 'Guest');
    await tester.pump(const Duration(milliseconds: 260));
    await tester.pumpAndSettle();

    expect(find.text('Alex'), findsNothing);
    expect(find.text('Guest'), findsOneWidget);
    expect(find.text('Something slipped'), findsNothing);

    await _savePlay(tester);
    final players = api.createdPlays.single['players'] as List;
    expect((players.single as Map)['name'], 'Guest');
  });
}
