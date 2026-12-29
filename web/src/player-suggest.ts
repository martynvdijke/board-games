import { relativeDate } from './relative-date'

/** One saved player returned by /players/suggest. */
export interface PlayerSuggestion {
  id: number
  name: string
  plays: number
  last_played_at?: string
}

/**
 * Move through suggestions and wrap around the list. -1 means no active
 * suggestion; moving up from nowhere lands on the last item.
 */
export function nextOptionIndex(current: number, count: number, delta: number): number {
  if (count <= 0) return -1
  if (current < 0 || current >= count) return delta >= 0 ? 0 : count - 1
  return (((current + delta) % count) + count) % count
}

/** Short secondary line for a suggestion: plays and when they last played. */
export function suggestionMeta(suggestion: PlayerSuggestion, now: Date = new Date()): string {
  const parts: string[] = []
  if (suggestion.plays > 0) {
    parts.push(`${suggestion.plays} ${suggestion.plays === 1 ? 'play' : 'plays'}`)
  }
  if (suggestion.last_played_at) {
    parts.push(relativeDate(suggestion.last_played_at, now))
  }
  return parts.join(' · ')
}
