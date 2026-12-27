import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/providers.dart';

import 'scanner_test_support.dart';

void main() {
  test('ownedGamesProvider pages through the whole owned collection', () async {
    final api = FakeShelfApi([
      for (var i = 1; i <= 150; i++)
        gameJson(id: i, name: 'Game $i', location: i.isEven ? 'Attic' : ''),
    ]);
    final container = ProviderContainer(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
    );
    addTearDown(container.dispose);

    final games = await container.read(ownedGamesProvider.future);
    expect(games.length, 150);
    final listRequests = api.requests
        .where((uri) => uri.path == '/api/v1/games')
        .toList();
    expect(listRequests.length, 2);
    expect(listRequests[0].queryParameters['offset'], '0');
    expect(listRequests[0].queryParameters['limit'], '100');
    expect(listRequests[0].queryParameters['status'], 'owned');
    expect(listRequests[1].queryParameters['offset'], '100');
  });

  test('GameQuery threads barcode into the games endpoint', () async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', barcode: '4006389229768'),
      gameJson(id: 2, name: 'Catan'),
    ]);
    final container = ProviderContainer(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
    );
    addTearDown(container.dispose);

    final page = await container.read(
      gamesProvider(const GameQuery(status: 'owned', barcode: '4006389229768'))
          .future,
    );
    expect(page.items.map((game) => game.name), ['Azul']);
    expect(page.hasMore, isFalse);
    final request = api.requests.last;
    expect(request.queryParameters['barcode'], '4006389229768');
  });
}
