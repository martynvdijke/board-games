import 'package:google_mlkit_text_recognition/google_mlkit_text_recognition.dart';
import 'package:image_picker/image_picker.dart';

/// Reads a game title from the cover in front of the camera.
///
/// Kept as an interface so widget tests can inject a fake reader.
abstract interface class CoverTitleReader {
  /// Captures a photo, recognises text, and returns the joined text, or `null`
  /// when the user cancels, no text is found, or anything fails.
  Future<String?> readTitleFromCamera();
}

/// Camera capture via `image_picker` followed by on-device ML Kit text
/// recognition (Latin script).
class MlKitCoverTitleReader implements CoverTitleReader {
  MlKitCoverTitleReader({ImagePicker? picker})
    : _picker = picker ?? ImagePicker();

  final ImagePicker _picker;

  @override
  Future<String?> readTitleFromCamera() async {
    final XFile? photo;
    try {
      photo = await _picker.pickImage(
        source: ImageSource.camera,
        maxWidth: 2000,
        imageQuality: 90,
      );
    } catch (_) {
      return null;
    }
    if (photo == null) return null;

    final recogniser = TextRecognizer(script: TextRecognitionScript.latin);
    try {
      final result = await recogniser.processImage(
        InputImage.fromFilePath(photo.path),
      );
      final text = result.text.trim();
      return text.isEmpty ? null : text;
    } catch (_) {
      return null;
    } finally {
      await recogniser.close();
    }
  }
}
