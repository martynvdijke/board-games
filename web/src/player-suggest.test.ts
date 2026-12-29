import { describe, expect, it } from 'vitest'
import { nextOptionIndex, suggestionMeta } from './player-suggest'

describe('nextOptionIndex', () => {
  it('starts at the first or last item from no selection', () => {
    expect(nextOptionIndex(-1, 3, 1)).toBe(0)
    expect(nextOptionIndex(-1, 3, -1)).toBe(2)
  })

  it('wraps around in both directions', () => {
    expect(nextOptionIndex(2, 3, 1)).toBe(0)
    expect(nextOptionIndex(0, 3, -1)).toBe(2)
  })

  it('returns -1 for an empty list', () => {
    expect(nextOptionIndex(0, 0, 1)).toBe(-1)
  })

  it('recovers when the current index is out of range', () => {
    expect(nextOptionIndex(9, 3, 1)).toBe(0)
    expect(nextOptionIndex(9, 3, -1)).toBe(2)
  })
})

describe('suggestionMeta', () => {
  const now = new Date(2026, 2, 15, 12)

  it('summarises plays and recency', () => {
    expect(suggestionMeta({ id: 1, name: 'Alex', plays: 4, last_played_at: '2026-03-13' }, now)).toBe('4 plays · 2 days ago')
  })

  it('uses the singular for one play and omits missing dates', () => {
    expect(suggestionMeta({ id: 1, name: 'Alex', plays: 1 }, now)).toBe('1 play')
    expect(suggestionMeta({ id: 1, name: 'Alex', plays: 0 }, now)).toBe('')
  })
})
