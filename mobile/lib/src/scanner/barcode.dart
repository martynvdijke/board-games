/// Normalises a scanned barcode: trims, removes whitespace and hyphens and
/// uppercases. Returns an empty string when the input has no content.
String normaliseBarcode(String raw) {
  final cleaned = raw.replaceAll(RegExp(r'[\s-]+'), '').toUpperCase();
  return cleaned;
}
