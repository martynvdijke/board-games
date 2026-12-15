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
      );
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

  int get filterCount => [
    players > 0,
    maxPlaytime > 0,
    minWeight > 0,
    maxWeight > 0,
    category.trim().isNotEmpty,
    mechanic.trim().isNotEmpty,
  ].where((active) => active).length;

  bool get hasFilters =>
      search.trim().isNotEmpty || status.isNotEmpty || filterCount > 0;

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
      other.mechanic == mechanic;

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
