import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/models.dart';
import '../providers.dart';

/// A player name input with server-backed typeahead suggestions.
///
/// Free text always stays valid: a failed or empty request simply hides the
/// suggestions and the typed name is saved as recorded. Selecting a suggestion
/// fills the canonical display name; the server resolves aliases on save.
class PlayerNameField extends ConsumerStatefulWidget {
  const PlayerNameField({
    super.key,
    required this.controller,
    required this.focusNode,
    this.fieldKey,
  });

  final TextEditingController controller;
  final FocusNode focusNode;
  final Key? fieldKey;

  @override
  ConsumerState<PlayerNameField> createState() => _PlayerNameFieldState();
}

class _PlayerNameFieldState extends ConsumerState<PlayerNameField> {
  static const _debounceDuration = Duration(milliseconds: 220);

  Future<Iterable<PlayerSummary>> _suggestions(TextEditingValue value) async {
    final query = value.text.trim().toLowerCase();
    if (query.isEmpty) return const <PlayerSummary>[];
    await Future<void>.delayed(_debounceDuration);
    if (!mounted) return const <PlayerSummary>[];
    // Typing moved on while we waited: let the newer options call win.
    if (widget.controller.text.trim().toLowerCase() != query) {
      return const <PlayerSummary>[];
    }
    try {
      final results = await ref.read(
        playerSuggestionsProvider(PlayerSuggestionQuery(query: query)).future,
      );
      if (!mounted) return const <PlayerSummary>[];
      if (widget.controller.text.trim().toLowerCase() != query) {
        return const <PlayerSummary>[];
      }
      return results;
    } catch (_) {
      // Suggestions are a convenience, never an error on the form.
      return const <PlayerSummary>[];
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return RawAutocomplete<PlayerSummary>(
      textEditingController: widget.controller,
      focusNode: widget.focusNode,
      optionsViewOpenDirection: OptionsViewOpenDirection.mostSpace,
      displayStringForOption: (option) => option.name,
      optionsBuilder: _suggestions,
      fieldViewBuilder: (context, controller, focusNode, onFieldSubmitted) {
        return TextField(
          key: widget.fieldKey,
          controller: controller,
          focusNode: focusNode,
          textCapitalization: TextCapitalization.words,
          textInputAction: TextInputAction.next,
          decoration: const InputDecoration(
            hintText: 'Player name',
            isDense: true,
          ),
        );
      },
      optionsViewBuilder: (context, onSelected, options) {
        final list = options.toList();
        final highlighted = AutocompleteHighlightedOption.of(context);
        return Material(
          elevation: 6,
          color: scheme.surface,
          borderRadius: BorderRadius.circular(14),
          clipBehavior: Clip.antiAlias,
          child: Container(
            constraints: const BoxConstraints(maxHeight: 260),
            decoration: BoxDecoration(
              borderRadius: BorderRadius.circular(14),
              border: Border.all(color: scheme.outlineVariant),
            ),
            child: ListView.separated(
              padding: EdgeInsets.zero,
              shrinkWrap: true,
              itemCount: list.length,
              separatorBuilder: (_, _) =>
                  Divider(height: 1, color: scheme.outlineVariant),
              itemBuilder: (context, index) {
                final option = list[index];
                return ListTile(
                  key: ValueKey('player-suggestion-${option.id}'),
                  dense: true,
                  selected: highlighted == index,
                  selectedTileColor: scheme.primaryContainer,
                  title: Text(
                    option.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                  trailing: Text(
                    option.playsLabel,
                    style: Theme.of(context).textTheme.labelSmall
                        ?.copyWith(color: scheme.onSurfaceVariant),
                  ),
                  onTap: () => onSelected(option),
                );
              },
            ),
          ),
        );
      },
    );
  }
}
