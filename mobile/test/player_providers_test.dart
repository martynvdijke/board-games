import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/providers.dart';

import 'player_test_support.dart';

void main() {
  test('playerSuggestionsProvider caches per normalized query', () async {
    final api = FakePlayersApi(
      summaries: [
        playerSummaryJson(
          id: 1,
          name: 'Thomas',
          plays: 4,
          wins: 2,
          aliases: ['Tom'],
        ),
      ],
    );
    final container = ProviderContainer(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
    );
    addTearDown(container.dispose);

    final first = await container.read(
      playerSuggestionsProvider(const PlayerSuggestionQuery(query: ' Thom '))
          .future,
    );
    final second = await container.read(
      playerSuggestionsProvider(const PlayerSuggestionQuery(query: 'thom'))
          .future,
    );

    expect(first.single.name, 'Thomas');
    expect(second.single.name, 'Thomas');
    final requests = api.requests
        .where((uri) => uri.path == '/api/v1/players')
        .toList();
    expect(requests, hasLength(1));
    expect(requests.single.queryParameters['q'], 'thom');
    expect(requests.single.queryParameters['limit'], '10');

    container.invalidate(playerSuggestionsProvider);
    await container.read(
      playerSuggestionsProvider(const PlayerSuggestionQuery(query: 'thom'))
          .future,
    );
    expect(
      api.requests.where((uri) => uri.path == '/api/v1/players').length,
      2,
    );
  });

  test('playersProvider sends the trimmed search query', () async {
    final api = FakePlayersApi(
      summaries: [playerSummaryJson(id: 1, name: 'Thomas', plays: 4)],
    );
    final container = ProviderContainer(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
    );
    addTearDown(container.dispose);

    final players = await container.read(playersProvider(' Tho ').future);

    expect(players.single.name, 'Thomas');
    final request = api.requests.single;
    expect(request.path, '/api/v1/players');
    expect(request.queryParameters['q'], 'Tho');
    expect(request.queryParameters['limit'], '50');
  });

  test('playerProfileProvider loads one profile', () async {
    final api = FakePlayersApi(
      profiles: [
        playerProfileJson(
          id: 7,
          name: 'Thomas',
          totalPlays: 4,
          wins: 2,
          preferredWeight: 'Medium',
        ),
      ],
    );
    final container = ProviderContainer(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
    );
    addTearDown(container.dispose);

    final profile = await container.read(playerProfileProvider(7).future);

    expect(profile.name, 'Thomas');
    expect(profile.totalPlays, 4);
    expect(profile.showRates, isTrue);
    expect(api.requests.single.path, '/api/v1/players/7');
  });
}
