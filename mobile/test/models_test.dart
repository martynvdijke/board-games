import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/api/models.dart';

void main() {
  test('Game parses snake_case payload and derives labels', () {
    final game = Game.fromJson({
      'id': 17,
      'bgg_id': 109,
      'name': 'A Feast for Odin',
      'year': 2016,
      'min_players': 1,
      'max_players': 4,
      'min_playtime': 30,
      'max_playtime': 120,
      'weight': 3.85,
      'user_rating': 8.5,
      'total_plays': 2,
      'favorite': true,
    });
    expect(game.name, 'A Feast for Odin');
    expect(game.playersLabel, '1–4 players');
    expect(game.timeLabel, '30–120 min');
    expect(game.playsLabel, '2 plays');
    expect(game.userRating, 8.5);
    expect(game.favorite, isTrue);
  });

  test('Stats accepts PascalCase nested structs from the Go API', () {
    final stats = Stats.fromJson({
      'year': 2026,
      'monthly': [
        {'Month': 1, 'Label': 'Jan', 'Count': 3},
      ],
      'total_plays': 3,
      'total_sessions': 2,
      'top_games': [
        {'Name': 'Wingspan', 'Count': 2},
      ],
      'leaderboard': [
        {'Name': 'Alex', 'Wins': 2, 'Plays': 3},
      ],
      'weight_bands': [
        {'Label': 'Light', 'Count': 1},
      ],
      'shelf': {'owned': 12, 'unplayed': 4, 'plays_this_year': 3},
    });
    expect(stats.monthly.single.label, 'Jan');
    expect(stats.topGames.single.name, 'Wingspan');
    expect(stats.leaderboard.single.wins, 2);
    expect(stats.shelf.owned, 12);
    expect(stats.maxMonth, 3);
  });

  test('Play parses players and labels local origin', () {
    final play = Play.fromJson({
      'id': 4,
      'game_id': 17,
      'game_name': 'Wingspan',
      'played_at': '2026-10-20',
      'origin': 'local',
      'players': [
        {'name': 'Alex', 'score': '42', 'is_winner': true},
      ],
    });
    expect(play.isLocal, isTrue);
    expect(play.playersLabel, 'Alex');
    expect(play.whenLabel, '20 Oct 2026');
  });

  test('Profile exposes initials', () {
    expect(
      const UserProfile(
        id: '1',
        email: 'a@b.c',
        name: 'Alex Doe',
        avatarUrl: '',
        role: 'admin',
        scopes: [],
      ).initials,
      'AD',
    );
  });

  test('AuthConfig parses sso enabled, disabled, and missing', () {
    final enabled = AuthConfig.fromJson({
      'demo': {'enabled': false},
      'sso': {'enabled': true},
    });
    expect(enabled.demo.enabled, isFalse);
    expect(enabled.sso.enabled, isTrue);

    final disabled = AuthConfig.fromJson({
      'demo': {'enabled': true},
      'sso': {'enabled': false},
    });
    expect(disabled.demo.enabled, isTrue);
    expect(disabled.sso.enabled, isFalse);

    final missing = AuthConfig.fromJson({
      'demo': {'enabled': false},
    });
    expect(missing.sso.enabled, isFalse);
  });

  test('DeviceAuthStart parses snake_case device flow payload', () {
    final start = DeviceAuthStart.fromJson({
      'device_code': 'dev-123',
      'user_code': 'ABCD-EFGH',
      'verification_uri': 'https://server/auth/device',
      'verification_uri_complete': 'https://server/auth/device?code=ABCD-EFGH',
      'expires_in': 600,
      'interval': 2,
    });
    expect(start.deviceCode, 'dev-123');
    expect(start.userCode, 'ABCD-EFGH');
    expect(start.verificationUri, 'https://server/auth/device');
    expect(
      start.verificationUriComplete,
      'https://server/auth/device?code=ABCD-EFGH',
    );
    expect(start.expiresIn, 600);
    expect(start.interval, 2);
  });

  test('PlayPlayer keeps player_id optional and out of write payloads', () {
    final linked = PlayPlayer.fromJson({
      'name': 'Tom',
      'score': '12',
      'is_winner': true,
      'is_first_play': false,
      'player_id': 7,
    });
    expect(linked.playerId, 7);
    expect(linked.toJson(), {
      'name': 'Tom',
      'score': '12',
      'is_winner': true,
      'is_first_play': false,
    });

    final legacy = PlayPlayer.fromJson({'name': 'Alex'});
    expect(legacy.playerId, isNull);
    expect(legacy.isFirstPlay, isFalse);
  });

  test('PlayerProfile parses aggregates and nested records', () {
    final profile = PlayerProfile.fromJson({
      'id': 7,
      'name': 'Thomas',
      'aliases': ['Thomas', 'Tom'],
      'total_plays': 6,
      'wins': 4,
      'win_rate': 0.6667,
      'show_rates': true,
      'first_plays': 2,
      'last_played_at': '2026-10-20',
      'preferred_weight': 'Medium',
      'per_game': [
        {
          'game_id': 3,
          'game_name': 'Wingspan',
          'plays': 4,
          'wins': 3,
          'win_rate': 0.75,
        },
      ],
      'head_to_head': [
        {
          'player_id': 9,
          'name': 'Sam',
          'shared_plays': 3,
          'wins': 2,
          'opponent_wins': 1,
        },
      ],
      'recent_plays': [
        {
          'play_id': 'p1',
          'game_id': 3,
          'game_name': 'Wingspan',
          'name': 'Tom',
          'played_at': '2026-10-20',
          'won': true,
        },
      ],
    });

    expect(profile.otherAliases, ['Tom']);
    expect(profile.playsLabel, '6 plays');
    expect(profile.winsLabel, '4 wins');
    expect(profile.firstPlaysLabel, '2 first plays');
    expect(profile.perGame.single.playsLabel, '4 plays');
    expect(profile.headToHead.single.sharedPlaysLabel, '3 shared plays');
    expect(profile.recentPlays.single.whenLabel, '20 Oct 2026');
    expect(profile.recentPlays.single.won, isTrue);
  });

  test('PlayerProfile tolerates missing fields and old show_rates', () {
    final sparse = PlayerProfile.fromJson({
      'id': 3,
      'name': 'Sam',
      'total_plays': 2,
    });
    expect(sparse.aliases, isEmpty);
    expect(sparse.showRates, isFalse);
    expect(sparse.perGame, isEmpty);
    expect(sparse.headToHead, isEmpty);
    expect(sparse.recentPlays, isEmpty);
    expect(sparse.playsLabel, '2 plays');

    final derived = PlayerProfile.fromJson({
      'id': 4,
      'name': 'Alex',
      'total_plays': 3,
    });
    expect(derived.showRates, isTrue);
  });

  test('PlayerSummary parses aliases and first_plays list tolerance', () {
    final summary = PlayerSummary.fromJson({
      'id': 7,
      'name': 'Thomas',
      'plays': 12,
      'wins': 5,
      'last_played_at': '2026-10-20',
      'aliases': ['thomas', 'Tom'],
    });
    expect(summary.playsLabel, '12 plays');
    expect(summary.winsLabel, '5 wins');
    expect(summary.otherAliases, ['Tom']);

    final profile = PlayerProfile.fromJson({
      'id': 7,
      'name': 'Thomas',
      'first_plays': [
        {'game_id': 3, 'game_name': 'Wingspan', 'played_at': '2026-10-20'},
      ],
    });
    expect(profile.firstPlays, 1);
    expect(profile.firstPlayEntries.single.gameName, 'Wingspan');
  });
}
