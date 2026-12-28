import 'package:flutter_test/flutter_test.dart';
import 'package:image_picker/image_picker.dart';
import 'package:shelf/src/scanner/cover_ocr.dart';

class _FakeImagePicker extends ImagePicker {
  _FakeImagePicker(this.photo);

  final XFile? photo;
  ImageSource? lastSource;
  int calls = 0;

  @override
  Future<XFile?> pickImage({
    required ImageSource source,
    double? maxWidth,
    double? maxHeight,
    int? imageQuality,
    CameraDevice preferredCameraDevice = CameraDevice.rear,
    bool requestFullMetadata = true,
  }) async {
    calls++;
    lastSource = source;
    return photo;
  }
}

void main() {
  test('camera cover capture saves the photo once before OCR', () async {
    final picker = _FakeImagePicker(XFile('/tmp/cover.jpg'));
    final events = <String>[];
    final reader = MlKitCoverTitleReader(
      picker: picker,
      savePhoto: (path) async => events.add('save:$path'),
      recogniseText: (path) async {
        events.add('ocr:$path');
        return 'WINGSPAN';
      },
    );

    final text = await reader.readTitleFromCamera();

    expect(text, 'WINGSPAN');
    expect(picker.lastSource, ImageSource.camera);
    expect(events, ['save:/tmp/cover.jpg', 'ocr:/tmp/cover.jpg']);
  });

  test('save failure still proceeds to OCR and returns text', () async {
    final picker = _FakeImagePicker(XFile('/tmp/cover.jpg'));
    var ocrCalls = 0;
    final reader = MlKitCoverTitleReader(
      picker: picker,
      savePhoto: (path) async => throw Exception('gallery denied'),
      recogniseText: (path) async {
        ocrCalls++;
        return 'AZUL';
      },
    );

    final text = await reader.readTitleFromCamera();

    expect(text, 'AZUL');
    expect(ocrCalls, 1);
  });

  test('cancelled capture neither saves nor runs OCR', () async {
    final picker = _FakeImagePicker(null);
    var saved = 0;
    var ocrCalls = 0;
    final reader = MlKitCoverTitleReader(
      picker: picker,
      savePhoto: (path) async => saved++,
      recogniseText: (path) async {
        ocrCalls++;
        return 'SHOULD NOT RUN';
      },
    );

    final text = await reader.readTitleFromCamera();

    expect(text, isNull);
    expect(saved, 0);
    expect(ocrCalls, 0);
  });
}
