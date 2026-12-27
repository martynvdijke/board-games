import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shelf/src/providers.dart';
import 'package:shelf/src/screens/qr_labels_screen.dart';
import 'package:shelf/src/theme/shelf_theme.dart';

import 'scanner_test_support.dart';

class _FakeLabelOutput implements LabelSheetOutput {
  int printCalls = 0;
  int shareCalls = 0;
  String? printFilename;
  String? shareFilename;
  String? shareSubject;
  Uint8List? lastBytes;
  bool throwOnPrint = false;

  @override
  Future<bool> printPdf(
    Uint8List bytes, {
    required String filename,
    required String name,
  }) async {
    printCalls++;
    printFilename = filename;
    lastBytes = bytes;
    if (throwOnPrint) throw StateError('printer unavailable');
    return true;
  }

  @override
  Future<bool> sharePdf(
    Uint8List bytes, {
    required String filename,
    String? subject,
    String? body,
  }) async {
    shareCalls++;
    shareFilename = filename;
    shareSubject = subject;
    lastBytes = bytes;
    return true;
  }
}

Future<void> _pumpLabels(
  WidgetTester tester, {
  required FakeShelfApi api,
  required _FakeLabelOutput output,
}) async {
  tester.view.physicalSize = const Size(430, 932);
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  await tester.pumpWidget(
    ProviderScope(
      overrides: [apiClientProvider.overrideWithValue(api.client())],
      child: MaterialApp(
        theme: ShelfTheme.light(),
        home: QrLabelsScreen(output: output),
      ),
    ),
  );
  await tester.pumpAndSettle();
}

Future<void> _tap(WidgetTester tester, Finder finder) async {
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
  await tester.tap(finder);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('selects games and locations and prints or shares the sheet', (
    tester,
  ) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
      gameJson(id: 2, name: 'Catan', location: 'Attic'),
    ]);
    final output = _FakeLabelOutput();
    await _pumpLabels(tester, api: api, output: output);

    expect(find.text('QR labels'), findsOneWidget);
    expect(find.text('Label sheet.'), findsOneWidget);
    expect(find.text('No labels selected'), findsOneWidget);
    expect(find.text('Azul'), findsOneWidget);
    expect(find.text('Catan'), findsOneWidget);

    await _tap(tester, find.text('Azul'));
    expect(find.text('1 label ready'), findsOneWidget);
    expect(find.text('1 game · 0 locations'), findsOneWidget);

    await _tap(tester, find.text('Locations'));
    expect(find.text('Living Room'), findsWidgets);
    expect(find.text('Attic'), findsWidgets);

    await _tap(tester, find.text('Living Room').last);
    expect(find.text('2 labels ready'), findsOneWidget);
    expect(find.text('1 game · 1 location'), findsOneWidget);

    await tester.enterText(find.byType(TextField), 'Garage');
    await _tap(tester, find.text('Add'));
    expect(find.text('3 labels ready'), findsOneWidget);
    expect(find.text('1 game · 2 locations'), findsOneWidget);
    expect(find.text('Garage'), findsWidgets);

    await _tap(tester, find.text('Print'));
    expect(output.printCalls, 1);
    expect(output.printFilename, 'the-shelf-labels.pdf');
    expect(String.fromCharCodes(output.lastBytes!.take(4)), '%PDF');
    expect(find.text('Sent to the printer.'), findsOneWidget);

    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    await _tap(tester, find.text('Share PDF'));
    expect(output.shareCalls, 1);
    expect(output.shareFilename, 'the-shelf-labels.pdf');
    expect(output.shareSubject, 'The Shelf QR labels');
    expect(find.text('Label sheet shared.'), findsOneWidget);
  });

  testWidgets('select all and clear work, actions disabled with no selection', (
    tester,
  ) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
      gameJson(id: 2, name: 'Catan', location: 'Attic'),
    ]);
    final output = _FakeLabelOutput();
    await _pumpLabels(tester, api: api, output: output);

    await _tap(tester, find.text('Print'));
    expect(output.printCalls, 0);
    expect(find.text('No labels selected'), findsOneWidget);

    await _tap(tester, find.text('Select all'));
    expect(find.text('2 of 2 games selected'), findsOneWidget);
    expect(find.text('2 labels ready'), findsOneWidget);
    expect(find.text('2 games · 0 locations'), findsOneWidget);

    await _tap(tester, find.text('Clear'));
    expect(find.text('0 of 2 games selected'), findsOneWidget);
    expect(find.text('No labels selected'), findsOneWidget);

    await _tap(tester, find.text('Share PDF'));
    expect(output.shareCalls, 0);
  });

  testWidgets('empty states explain how to get labels', (tester) async {
    final api = FakeShelfApi([]);
    final output = _FakeLabelOutput();
    await _pumpLabels(tester, api: api, output: output);

    expect(find.text('No games to label yet'), findsOneWidget);
    await _tap(tester, find.text('Locations'));
    expect(find.text('No locations yet'), findsOneWidget);
  });

  testWidgets('print failures show an inline error', (tester) async {
    final api = FakeShelfApi([
      gameJson(id: 1, name: 'Azul', location: 'Living Room'),
    ]);
    final output = _FakeLabelOutput()..throwOnPrint = true;
    await _pumpLabels(tester, api: api, output: output);

    await _tap(tester, find.text('Azul'));
    await _tap(tester, find.text('Print'));
    expect(output.printCalls, 1);
    expect(
      find.text('Could not open the print dialog. Try again.'),
      findsOneWidget,
    );
    expect(find.text('Sent to the printer.'), findsNothing);
  });
}
