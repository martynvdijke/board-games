import 'package:gal/gal.dart';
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

typedef CoverPhotoSaver = Future<void> Function(String path);
typedef CoverTextRecogniser = Future<String?> Function(String path);

/// Camera capture via `image_picker` followed by on-device ML Kit text
/// recognition (Latin script). The captured cover photo is also saved to the
/// device gallery; a save failure never blocks recognition.
class MlKitCoverTitleReader implements CoverTitleReader {
  MlKitCoverTitleReader({
    ImagePicker? picker,
    CoverPhotoSaver? savePhoto,
    CoverTextRecogniser? recogniseText,
  }) : _picker = picker ?? ImagePicker(),
       _savePhoto = savePhoto ?? _saveToGallery,
       _recogniseText = recogniseText ?? _recogniseWithMlKit;

  final ImagePicker _picker;
  final CoverPhotoSaver _savePhoto;
  final CoverTextRecogniser _recogniseText;

  static Future<void> _saveToGallery(String path) => Gal.putImage(path);

  static Future<String?> _recogniseWithMlKit(String path) async {
    final recogniser = TextRecognizer(script: TextRecognitionScript.latin);
    try {
      final result = await recogniser.processImage(
        InputImage.fromFilePath(path),
      );
      final text = result.text.trim();
      return text.isEmpty ? null : text;
    } catch (_) {
      return null;
    } finally {
      await recogniser.close();
    }
  }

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

    try {
      await _savePhoto(photo.path);
    } catch (_) {
      // Saving the photo is a convenience; keep reading the cover regardless.
    }

    return _recogniseText(photo.path);
  }
}
