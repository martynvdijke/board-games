import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/providers.dart';
import 'package:shelf/src/screens/scanner_screen.dart';
import 'package:shelf/src/theme/shelf_theme.dart';

import 'scanner_test_support.dart';

Future<ScannerCodeCallback> _pumpScanner(
  WidgetTester tester, {
  required FakeShelfApi api,
  FakeCoverTitleReader? reader,
}) async {
  tester.view.physicalSize = const Size(430, 932);
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  late ScannerCodeCallback emit;
  await tester.pumpWidget(
    ProviderScope(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
      child: MaterialApp(
        theme: ShelfTheme.light(),
        home: ScannerScreen(
          coverTitleReader: reader ?? FakeCoverTitleReader(null),
          cameraBuilder: (context, {required onCode, required paused}) {
            emit = onCode;
            return FakeScannerCamera(
              paused: paused,
              onEmit: () => onCode('shelf://game/1', isQr: true),
            );
          },
        ),
      ),
    ),
  );
  await tester.pumpAndSettle();
  return emit;
}

Future<void> _emit(
  WidgetTester tester,
  ScannerCodeCallback emit,
  String code, {
  bool isQr = false,
}) async {
  emit(code, isQr: isQr);
  await tester.pump();
  await tester.pumpAndSettle();
}

Future<void> _tap(WidgetTester tester, Finder finder) async {
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
  await tester.tap(finder);
  await tester.pumpAndSettle();
}

Future<void> _enterSearch(WidgetTester tester, String query) async {
  final field = find.byType(TextField).last;
  await tester.ensureVisible(field);
  await tester.pumpAndSettle();
  await tester.enterText(field, query);
  await tester.pump(const Duration(milliseconds: 400));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('game QR shows result and edits location', (tester) async {
    final api = FakeShelfApi([
      gameJson(
        id: 1,
        name: 'Wingspan',
        location: 'Living Room',
        barcode: '123',
      ),
    ]);
    final emit = await _pumpScanner(tester, api: api);
    expect(find.text('Scanner'), findsOneWidget);
    expect(find.text('Lookup'), findsOneWidget);
    expect(find.text('Shelve'), findsOneWidget);
    expect(find.text('QR labels'), findsOneWidget);
    expect(find.text('CAMERA LIVE'), findsOneWidget);

    await _emit(tester, emit, 'shelf://game/1', isQr: true);
    expect(find.text('Wingspan'), findsOneWidget);
    expect(find.text('In your collection'), findsOneWidget);
    expect(find.text('Living Room'), findsOneWidget);
    expect(find.text('Open game'), findsOneWidget);
    expect(find.text('Edit location'), findsOneWidget);
    expect(find.text('Scan another'), findsOneWidget);
    expect(find.text('CAMERA PAUSED'), findsOneWidget);

    await _tap(tester, find.text('Edit location'));
    expect(find.text('Save location'), findsOneWidget);
    await tester.enterText(find.byType(TextField).last, 'Attic');
    await _tap(tester, find.text('Save location'));
    expect(api.patches.last['location'], 'Attic');
    expect(find.text('Attic'), findsOneWidget);
    expect(find.text('Location updated.'), findsOneWidget);

    await _tap(tester, find.text('Scan another'));
    expect(find.text('In your collection'), findsNothing);
    expect(find.text('CAMERA LIVE'), findsOneWidget);
  });

  testWidgets('unknown barcode searches and links to a game', (tester) async {
    final api = FakeShelfApi([gameJson(id: 1, name: 'Catan')]);
    final emit = await _pumpScanner(tester, api: api);
    await _emit(tester, emit, '4006-389 229768');
    expect(find.text('This barcode isn’t linked yet'), findsOneWidget);
    expect(find.textContaining('4006389229768'), findsWidgets);

    await _enterSearch(tester, 'cat');
    expect(find.text('Catan'), findsOneWidget);
    await _tap(tester, find.text('Catan'));
    expect(find.text('Link this barcode?'), findsOneWidget);
    expect(find.text('Link this barcode to Catan?'), findsOneWidget);
    await _tap(tester, find.text('Link barcode'));
    expect(api.patches.last, {'barcode': '4006389229768'});
    expect(find.text('In your collection'), findsOneWidget);
    expect(find.text('Barcode linked to Catan.'), findsOneWidget);
  });

  testWidgets('unknown barcode conflict keeps the code and offers retry', (
    tester,
  ) async {
    final api = FakeShelfApi([gameJson(id: 1, name: 'Catan')])
      ..conflictOnBarcodeForGame = 1;
    final emit = await _pumpScanner(tester, api: api);
    await _emit(tester, emit, '4006389229768');
    await _enterSearch(tester, 'cat');
    await _tap(tester, find.text('Catan'));
    await _tap(tester, find.text('Link barcode'));

    expect(
      find.textContaining('already linked to another game'),
      findsOneWidget,
    );
    expect(find.text('In your collection'), findsNothing);
    expect(find.textContaining('4006389229768'), findsWidgets);
    expect(find.text('Try again'), findsOneWidget);
    expect(find.text('Catan'), findsWidgets);
  });

  testWidgets('location QR lists games and shelving from lookup', (
    tester,
  ) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
      gameJson(id: 2, name: 'Catan', location: 'Attic'),
    ]);
    final emit = await _pumpScanner(tester, api: api);
    await _emit(tester, emit, 'shelf://location/Living%20Room', isQr: true);
    expect(find.text('Owned games on this shelf'), findsOneWidget);
    expect(find.text('Azul'), findsOneWidget);
    expect(find.text('Catan'), findsNothing);
    expect(find.text('1 game'), findsOneWidget);

    await _tap(tester, find.text('Shelve a game here'));
    expect(
      find.textContaining('Location set to “Living Room”'),
      findsOneWidget,
    );
    await _emit(tester, emit, 'shelf://game/1', isQr: true);
    expect(find.text('STEP 2 · CHOOSE A LOCATION'), findsOneWidget);
    expect(find.text('Azul'), findsOneWidget);
    final field = tester.widget<TextField>(find.byType(TextField).last);
    expect(field.controller?.text, 'Living Room');

    await _tap(tester, find.text('Shelve game'));
    expect(api.patches.last['location'], 'Living Room');
    expect(find.text('Shelved Azul in Living Room.'), findsOneWidget);
    expect(find.text('Which game are you shelving?'), findsOneWidget);
  });

  testWidgets('shelve mode chooses an existing location chip', (tester) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
      gameJson(id: 2, name: 'Catan', location: 'Attic'),
    ]);
    final emit = await _pumpScanner(tester, api: api);
    await _tap(tester, find.text('Shelve'));
    expect(find.text('Which game are you shelving?'), findsOneWidget);
    expect(find.text('Identify game'), findsOneWidget);
    expect(find.text('Choose location'), findsOneWidget);
    await _emit(tester, emit, 'shelf://game/1', isQr: true);
    expect(find.text('STEP 2 · CHOOSE A LOCATION'), findsOneWidget);
    await _tap(tester, find.widgetWithText(ChoiceChip, 'Attic'));
    final field = tester.widget<TextField>(find.byType(TextField).last);
    expect(field.controller?.text, 'Attic');

    await _tap(tester, find.text('Shelve game'));
    expect(api.patches.last['location'], 'Attic');
    expect(find.text('Shelved Azul in Attic.'), findsOneWidget);
    expect(find.text('Which game are you shelving?'), findsOneWidget);
  });

  testWidgets('shelve mode accepts a scanned location and typed location', (
    tester,
  ) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
    ]);
    final emit = await _pumpScanner(tester, api: api);
    await _tap(tester, find.text('Shelve'));
    await _emit(tester, emit, 'shelf://game/1', isQr: true);
    await _emit(tester, emit, 'shelf://location/Garage', isQr: true);
    expect(find.textContaining('Location set to “Garage”'), findsOneWidget);
    final field = tester.widget<TextField>(find.byType(TextField).last);
    expect(field.controller?.text, 'Garage');

    await tester.enterText(find.byType(TextField).last, 'Basement');
    await _tap(tester, find.text('Shelve game'));
    expect(api.patches.last['location'], 'Basement');
    expect(find.text('Shelved Azul in Basement.'), findsOneWidget);
  });

  testWidgets('cover OCR matches the best candidate', (tester) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Wingspan', location: 'Living Room'),
      gameJson(id: 2, name: 'Azul', location: 'Attic'),
    ]);
    final reader = FakeCoverTitleReader('WINGSPAN\nA relaxing bird game');
    await _pumpScanner(tester, api: api, reader: reader);

    await _tap(tester, find.text('Read cover title'));
    expect(reader.calls, 1);
    expect(find.text('Closest matches from the cover'), findsOneWidget);
    expect(find.text('BEST MATCH'), findsOneWidget);
    expect(find.text('Wingspan'), findsOneWidget);

    await _tap(tester, find.text('Wingspan'));
    expect(find.text('In your collection'), findsOneWidget);
    expect(find.text('Living Room'), findsOneWidget);
  });

  testWidgets('cover OCR cancel or failure offers search', (tester) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Wingspan', location: 'Living Room'),
    ]);
    final reader = FakeCoverTitleReader(null);
    await _pumpScanner(tester, api: api, reader: reader);

    await _tap(tester, find.text('Read cover title'));
    expect(
      find.textContaining('No title could be read from that photo'),
      findsOneWidget,
    );
    expect(find.text('Search collection'), findsOneWidget);
    await _tap(tester, find.text('Search collection'));
    expect(find.text('SEARCH YOUR SHELF'), findsOneWidget);
  });

  testWidgets('collection search works without the camera', (tester) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Catan', location: 'Attic'),
    ]);
    final emit = await _pumpScanner(tester, api: api);
    expect(emit, isNotNull);

    await _tap(tester, find.text('Search shelf'));
    expect(find.text('SEARCH YOUR SHELF'), findsOneWidget);
    await _enterSearch(tester, 'cat');
    await _tap(tester, find.text('Catan'));
    expect(find.text('In your collection'), findsOneWidget);
    expect(find.text('Attic'), findsOneWidget);
  });
}
