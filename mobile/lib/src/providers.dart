import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'api/api_client.dart';
import 'api/models.dart';
import 'auth/auth_controller.dart';

final authProfileProvider = Provider<UserProfile?>(
  (ref) => ref.watch(authControllerProvider).profile,
);

final apiClientProvider = Provider<ApiClient>((ref) {
  final auth = ref.watch(authControllerProvider);
  final client = ApiClient(
    serverUrl: auth.serverUrl,
    token: auth.token,
    onUnauthorized: () {
      unawaited(ref.read(authControllerProvider.notifier).handleUnauthorized());
    },
  );
  ref.onDispose(client.close);
  return client;
});

final gamesProvider = FutureProvider.autoDispose.family<GamesPage, GameQuery>((
  ref,
  query,
) async {
  return ref
      .watch(apiClientProvider)
      .games(
        query: query.search,
        status: query.status,
        sort: query.sort,
        limit: 60,
        players: query.players,
        maxPlaytime: query.maxPlaytime,
        minWeight: query.minWeight,
        maxWeight: query.maxWeight,
        category: query.category,
        mechanic: query.mechanic,
        barcode: query.barcode,
      );
});

/// Loads every owned game on the shelf, page by page, for scanner lookups,
/// cover-title matching and QR label selection.
final ownedGamesProvider = FutureProvider.autoDispose<List<Game>>((ref) async {
  final client = ref.watch(apiClientProvider);
  const pageSize = 100;
  final games = <Game>[];
  final seen = <int>{};
  var offset = 0;
  for (var pageIndex = 0; pageIndex < 200; pageIndex++) {
    final page = await client.games(
      status: 'owned',
      sort: 'name',
      limit: pageSize,
      offset: offset,
    );
    var added = 0;
    for (final game in page.items) {
      if (seen.add(game.id)) {
        games.add(game);
        added++;
      }
    }
    if (!page.hasMore || page.items.isEmpty || added == 0) break;
    offset += page.items.length;
  }
  return games;
});

final gameProvider = FutureProvider.autoDispose.family<GameDetail, int>((
  ref,
  id,
) async {
  return ref.watch(apiClientProvider).game(id);
});

final playsProvider = FutureProvider.autoDispose.family<PlaysPage, PlayQuery>((
  ref,
  query,
) async {
  return ref
      .watch(apiClientProvider)
      .plays(gameId: query.gameId, year: query.year, limit: 100);
});

final statsProvider = FutureProvider.autoDispose.family<Stats, int>((
  ref,
  year,
) async {
  return ref.watch(apiClientProvider).stats(year: year);
});

final syncProvider = FutureProvider.autoDispose<SyncRun?>((ref) async {
  return ref.watch(apiClientProvider).sync();
});

/// Suggestions for the play form. Kept alive per normalized query for the
/// session after a successful fetch so retyping a name does not hammer the
/// server; auth changes rebuild the API client and refresh it naturally.
final playerSuggestionsProvider = FutureProvider.autoDispose
    .family<List<PlayerSummary>, PlayerSuggestionQuery>((ref, query) async {
      final client = ref.watch(apiClientProvider);
      // Hold the cache while the request is in flight; on failure release it
      // so an error is not kept for the session.
      final link = ref.keepAlive();
      try {
        return await client.players(
          query: query.normalizedQuery,
          limit: query.limit,
        );
      } catch (_) {
        link.close();
        rethrow;
      }
    });

/// All saved players (server-clamped to the recent list) for PlayersScreen.
final playersProvider = FutureProvider.autoDispose
    .family<List<PlayerSummary>, String>((ref, query) async {
      return ref
          .watch(apiClientProvider)
          .players(query: query.trim(), limit: 50);
    });

/// One player's profile, including aggregates and rate flags.
final playerProfileProvider = FutureProvider.autoDispose
    .family<PlayerProfile, int>((ref, id) async {
      return ref.watch(apiClientProvider).player(id);
    });

class GameQuery {
  const GameQuery({
    this.search = '',
    this.status = '',
    this.sort = 'name',
    this.players = 0,
    this.maxPlaytime = 0,
    this.minWeight = 0,
    this.maxWeight = 0,
    this.category = '',
    this.mechanic = '',
    this.barcode = '',
  });

  final String search;
  final String status;
  final String sort;
  final int players;
  final int maxPlaytime;
  final double minWeight;
  final double maxWeight;
  final String category;
  final String mechanic;
  final String barcode;

  int get filterCount => [
    players > 0,
    maxPlaytime > 0,
    minWeight > 0,
    maxWeight > 0,
    category.trim().isNotEmpty,
    mechanic.trim().isNotEmpty,
  ].where((active) => active).length;

  bool get hasFilters =>
      search.trim().isNotEmpty ||
      status.isNotEmpty ||
      barcode.trim().isNotEmpty ||
      filterCount > 0;

  @override
  bool operator ==(Object other) =>
      other is GameQuery &&
      other.search == search &&
      other.status == status &&
      other.sort == sort &&
      other.players == players &&
      other.maxPlaytime == maxPlaytime &&
      other.minWeight == minWeight &&
      other.maxWeight == maxWeight &&
      other.category == category &&
      other.mechanic == mechanic &&
      other.barcode == barcode;

  @override
  int get hashCode => Object.hash(
    search,
    status,
    sort,
    players,
    maxPlaytime,
    minWeight,
    maxWeight,
    category,
    mechanic,
    barcode,
  );
}

class PlayQuery {
  const PlayQuery({this.gameId, this.year});
  final int? gameId;
  final int? year;

  @override
  bool operator ==(Object other) =>
      other is PlayQuery && other.gameId == gameId && other.year == year;

  @override
  int get hashCode => Object.hash(gameId, year);
}

class PlayerSuggestionQuery {
  const PlayerSuggestionQuery({this.query = '', this.limit = 10});

  final String query;
  final int limit;

  String get normalizedQuery => query.trim().toLowerCase();

  @override
  bool operator ==(Object other) =>
      other is PlayerSuggestionQuery &&
      other.normalizedQuery == normalizedQuery &&
      other.limit == limit;

  @override
  int get hashCode => Object.hash(normalizedQuery, limit);
}
