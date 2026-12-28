import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

void main() {
  test('manifest allows legacy storage for saving camera photos', () {
    final manifest = File('android/app/src/main/AndroidManifest.xml')
        .readAsStringSync();

    expect(
      RegExp(
        r'<uses-permission\s+android:name="android\.permission\.WRITE_EXTERNAL_STORAGE"\s+android:maxSdkVersion="29"\s*/>',
      ).hasMatch(manifest),
      isTrue,
    );
    expect(
      manifest,
      contains('android:name="android.permission.CAMERA"'),
    );
  });
}
