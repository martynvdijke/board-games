import 'dart:typed_data';

import 'package:pdf/pdf.dart';
import 'package:pdf/widgets.dart' as pw;

import '../api/models.dart';
import 'qr_payload.dart';

/// One printable QR label: the encoded payload plus its caption and detail.
class QrLabel {
  const QrLabel({required this.qrData, required this.caption, this.detail});

  final String qrData;
  final String caption;
  final String? detail;

  @override
  bool operator ==(Object other) =>
      other is QrLabel &&
      other.qrData == qrData &&
      other.caption == caption &&
      other.detail == detail;

  @override
  int get hashCode => Object.hash(qrData, caption, detail);
}

/// Distinct, trimmed, non-empty locations across [games], sorted
/// case-insensitively. Case-insensitive duplicates keep their first spelling.
List<String> distinctLocations(List<Game> games) {
  final seen = <String>{};
  final result = <String>[];
  for (final game in games) {
    final location = game.location.trim();
    if (location.isEmpty) continue;
    final key = location.toLowerCase();
    if (seen.add(key)) result.add(location);
  }
  result.sort((a, b) => a.toLowerCase().compareTo(b.toLowerCase()));
  return result;
}

/// One label per game, with its shelf location as detail when present.
List<QrLabel> buildGameLabels(List<Game> games) {
  return [
    for (final game in games)
      QrLabel(
        qrData: gameQrData(game.id),
        caption: game.name,
        detail: game.location.trim().isEmpty ? null : game.location.trim(),
      ),
  ];
}

/// One label per location.
List<QrLabel> buildLocationLabels(List<String> locations) {
  final seen = <String>{};
  final labels = <QrLabel>[];
  for (final raw in locations) {
    final location = raw.trim();
    if (location.isEmpty) continue;
    if (!seen.add(location.toLowerCase())) continue;
    labels.add(QrLabel(qrData: locationQrData(location), caption: location));
  }
  return labels;
}

const int _columns = 3;
const int _rows = 8;
const int _perPage = _columns * _rows;
const double _labelWidthMm = 63.5;
const double _labelHeightMm = 33.9;
const double _mm = 72 / 25.4;

/// Builds an A4 PDF sheet of QR labels laid out 3 columns × 8 rows
/// (~63.5 × 33.9 mm labels), paginated as needed. Ready to print or share.
Future<Uint8List> buildLabelSheetPdf(
  List<QrLabel> labels, {
  String title = 'The Shelf',
}) async {
  final document = pw.Document();
  final chunks = <List<QrLabel>>[];
  if (labels.isEmpty) {
    chunks.add(const []);
  } else {
    for (var i = 0; i < labels.length; i += _perPage) {
      chunks.add(
        labels.sublist(
          i,
          i + _perPage > labels.length ? labels.length : i + _perPage,
        ),
      );
    }
  }

  final labelWidth = _labelWidthMm * _mm;
  final labelHeight = _labelHeightMm * _mm;

  for (final chunk in chunks) {
    document.addPage(
      pw.Page(
        pageFormat: PdfPageFormat.a4,
        margin: const pw.EdgeInsets.fromLTRB(14, 14, 14, 14),
        build: (context) {
          final rows = <pw.Widget>[];
          for (var row = 0; row < _rows; row++) {
            final cells = <pw.Widget>[];
            for (var col = 0; col < _columns; col++) {
              final index = row * _columns + col;
              final label = index < chunk.length ? chunk[index] : null;
              cells.add(
                pw.SizedBox(
                  width: labelWidth,
                  height: labelHeight,
                  child: label == null ? pw.SizedBox() : _buildLabelCell(label),
                ),
              );
            }
            rows.add(pw.Row(children: cells));
          }
          return pw.Column(
            crossAxisAlignment: pw.CrossAxisAlignment.start,
            children: [
              pw.Padding(
                padding: const pw.EdgeInsets.only(left: 2, bottom: 4),
                child: pw.Text(
                  title,
                  style: pw.TextStyle(fontSize: 9, color: PdfColors.grey700),
                ),
              ),
              ...rows,
            ],
          );
        },
      ),
    );
  }

  return document.save();
}

pw.Widget _buildLabelCell(QrLabel label) {
  return pw.Container(
    padding: const pw.EdgeInsets.all(3),
    decoration: pw.BoxDecoration(
      border: pw.Border.all(color: PdfColors.grey400, width: 0.4),
    ),
    child: pw.Row(
      crossAxisAlignment: pw.CrossAxisAlignment.center,
      children: [
        pw.BarcodeWidget(
          barcode: pw.Barcode.qrCode(),
          data: label.qrData,
          width: 58,
          height: 58,
        ),
        pw.SizedBox(width: 4),
        pw.Expanded(
          child: pw.Column(
            mainAxisAlignment: pw.MainAxisAlignment.center,
            crossAxisAlignment: pw.CrossAxisAlignment.start,
            children: [
              pw.Text(
                label.caption,
                maxLines: 3,
                overflow: pw.TextOverflow.clip,
                style: pw.TextStyle(
                  fontSize: 8,
                  fontWeight: pw.FontWeight.bold,
                ),
              ),
              if (label.detail != null && label.detail!.trim().isNotEmpty)
                pw.Padding(
                  padding: const pw.EdgeInsets.only(top: 2),
                  child: pw.Text(
                    label.detail!,
                    maxLines: 2,
                    overflow: pw.TextOverflow.clip,
                    style: const pw.TextStyle(
                      fontSize: 6.5,
                      color: PdfColors.grey700,
                    ),
                  ),
                ),
            ],
          ),
        ),
      ],
    ),
  );
}
