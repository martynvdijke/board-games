import { track } from './analytics'
import { debounce } from './debounce'
import { nextOptionIndex, suggestionMeta, type PlayerSuggestion } from './player-suggest'
import { shelfQuery } from './url'

const CSRF = document.querySelector<HTMLMetaElement>('meta[name="csrf-token"]')?.content ?? ''

function resolvedTheme(): 'light' | 'dark' {
  const explicit = document.documentElement.dataset.theme
  if (explicit === 'light' || explicit === 'dark') return explicit
  return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

function applyTheme(theme: string): void {
  if (theme === 'system') {
    document.documentElement.dataset.theme = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
    document.documentElement.dataset.themePreference = 'system'
  } else {
    document.documentElement.dataset.theme = theme
    document.documentElement.dataset.themePreference = theme
  }
}

async function persistTheme(theme: string): Promise<void> {
  if (!CSRF) {
    document.cookie = `shelf_theme=${theme}; path=/; max-age=31536000; samesite=lax`
    return
  }
  const body = new FormData()
  body.set('theme', theme)
  try {
    await fetch('/settings/theme', {
      method: 'POST',
      headers: { Accept: 'application/json', 'X-CSRF-Token': CSRF },
      body,
    })
  } catch {
    /* The visual preference still applies for this page. */
  }
}

function initTheme(): void {
  window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
    if (document.documentElement.dataset.themePreference === 'system') applyTheme('system')
  })

  document.querySelectorAll<HTMLButtonElement>('[data-theme-toggle]').forEach((button) => {
    button.addEventListener('click', () => {
      const next = resolvedTheme() === 'dark' ? 'light' : 'dark'
      applyTheme(next)
      track('theme_changed', { theme: next })
      void persistTheme(next)
    })
  })

  document.querySelectorAll<HTMLFormElement>('[data-theme-form]').forEach((form) => {
    form.addEventListener('submit', (event) => {
      const submitter = (event as SubmitEvent).submitter as HTMLButtonElement | null
      if (!submitter || submitter.name !== 'theme') return
      event.preventDefault()
      const theme = submitter.value
      applyTheme(theme)
      form.querySelectorAll<HTMLElement>('[data-theme-choice]').forEach((choice) => {
        choice.classList.toggle('is-active', choice.dataset.themeChoice === theme)
      })
      track('theme_changed', { theme })
      const body = new FormData(form)
      body.set('theme', theme)
      void fetch(form.action, {
        method: 'POST',
        headers: { Accept: 'application/json', 'X-CSRF-Token': CSRF },
        body,
      }).catch(() => undefined)
    })
  })
}

function initToast(): void {
  const toast = document.querySelector<HTMLElement>('[data-toast]')
  if (!toast) return
  const close = () => toast.remove()
  toast.querySelector('[data-toast-close]')?.addEventListener('click', close)
  window.setTimeout(close, 6000)
}

function initConfirmations(): void {
  document.addEventListener('submit', (event) => {
    const form = event.target as HTMLFormElement
    const message = form.dataset?.confirm
    if (message && !window.confirm(message)) {
      event.preventDefault()
    }
  })
}

function initCopy(): void {
  document.querySelectorAll<HTMLButtonElement>('[data-copy]').forEach((button) => {
    button.addEventListener('click', async () => {
      const target = document.querySelector<HTMLInputElement>('[data-copy-value]')
      if (!target) return
      try {
        await navigator.clipboard.writeText(target.value)
      } catch {
        target.select()
        document.execCommand('copy')
      }
      const original = button.innerHTML
      button.textContent = 'Copied'
      window.setTimeout(() => { button.innerHTML = original }, 1600)
    })
  })
}

function initFilters(): void {
  const form = document.querySelector<HTMLFormElement>('[data-filter-form]')
  const results = document.querySelector<HTMLElement>('#shelf-results')
  if (!form || !results) return
  const searchForm = form
  const resultPane = results

  const toggle = document.querySelector<HTMLButtonElement>('[data-filter-toggle]')
  const advanced = document.querySelector<HTMLElement>('#advanced-filters')
  toggle?.addEventListener('click', () => {
    if (!advanced) return
    const open = advanced.hidden
    advanced.hidden = !open
    toggle.setAttribute('aria-expanded', String(open))
  })

  const search = form.querySelector<HTMLInputElement>('[data-search]')
  const clear = form.querySelector<HTMLButtonElement>('[data-search-clear]')
  const searchKbd = form.querySelector<HTMLElement>('[data-search-kbd]')
  const syncClear = () => {
    const empty = !search || search.value === ''
    if (clear) clear.hidden = empty
    if (searchKbd) searchKbd.hidden = !empty
  }
  syncClear()
  search?.addEventListener('input', syncClear)
  clear?.addEventListener('click', () => {
    if (!search) return
    search.value = ''
    syncClear()
    search.focus()
    void load()
  })

  let controller: AbortController | undefined
  let desired = 0

  // "/" focuses the shelf search from anywhere, Ctrl/Cmd+K does the same on
  // keyboards without a slash, and Escape clears an active query.
  document.addEventListener('keydown', (event) => {
    const target = event.target as HTMLElement | null
    const typing = Boolean(target?.closest('input, textarea, select, [contenteditable="true"]'))
    const findShortcut = (!typing && event.key === '/') || ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k')
    if (findShortcut && search) {
      event.preventDefault()
      search.focus()
      search.select()
      return
    }
    if (event.key === 'Escape' && search && document.activeElement === search && search.value !== '') {
      event.preventDefault()
      search.value = ''
      syncClear()
      void load()
    }
  })

  form.querySelectorAll<HTMLSelectElement>('[data-autosubmit]').forEach((select) => {
    select.addEventListener('change', () => form.requestSubmit())
  })

  const statusChips = Array.from(searchForm.querySelectorAll<HTMLButtonElement>('button[name="status"]'))
  let activeStatus = statusChips.find((chip) => chip.classList.contains('is-active'))?.value ?? ''

  function syncStatusChips(): void {
    for (const chip of statusChips) {
      const active = chip.value === activeStatus
      chip.classList.toggle('is-active', active)
      chip.setAttribute('aria-pressed', String(active))
    }
  }

  async function load(submitter?: HTMLElement | null): Promise<void> {
    const request = ++desired
    controller?.abort()
    controller = new AbortController()
    if (submitter instanceof HTMLButtonElement && submitter.name === 'status') {
      activeStatus = submitter.value
    }
    const params = new URLSearchParams(shelfQuery(searchForm, submitter))
    if (!params.has('status') && activeStatus) params.set('status', activeStatus)
    params.sort()
    const query = params.toString()
    const url = `/partials/games${query ? `?${query}` : ''}`
    resultPane.setAttribute('aria-busy', 'true')
    try {
      const response = await fetch(url, {
        headers: { Accept: 'text/html', 'X-Requested-With': 'fetch' },
        signal: controller.signal,
      })
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const html = await response.text()
      if (request !== desired) return
      resultPane.innerHTML = html
      history.replaceState(null, '', `/${query ? `?${query}` : ''}`)
      syncStatusChips()
      const activeCount = resultPane.querySelector<HTMLElement>('[data-active-count]')?.dataset.activeCount ?? '0'
      const filterCount = document.querySelector<HTMLElement>('[data-filter-count]')
      if (filterCount) {
        filterCount.textContent = activeCount
        filterCount.hidden = activeCount === '0'
      }
      const count = resultPane.querySelector('[data-result-count]')?.textContent?.trim() ?? ''
      const announcement = document.querySelector<HTMLElement>('#result-count')
      if (announcement && announcement.textContent !== count) announcement.textContent = count
    } catch (error) {
      if ((error as DOMException).name === 'AbortError') return
      window.location.assign(`/${query ? `?${query}` : ''}`)
    } finally {
      if (request === desired) resultPane.setAttribute('aria-busy', 'false')
    }
  }

  const debouncedLoad = debounce(() => void load(), 240)
  const trackSearch = debounce(() => track('shelf_search', { has_query: true }), 700)
  search?.addEventListener('input', (event) => {
    if ((event as InputEvent).inputType === 'insertCompositionText') return
    debouncedLoad()
    if (search.value.trim() !== '') trackSearch()
  })
  form.addEventListener('submit', (event) => {
    event.preventDefault()
    debouncedLoad.cancel()
    void load((event as SubmitEvent).submitter as HTMLElement | null)
  })
}

// initPlaySubmitGuard stops a double click from sending the same play twice.
// The server-side client_id is the real protection; this only improves the
// browser experience and is harmless when JavaScript is unavailable.
function initPlaySubmitGuard(): void {
  const form = document.querySelector<HTMLFormElement>('[data-play-form]')
  if (!form) return
  form.addEventListener('submit', () => {
    if (!form.reportValidity()) return
    const submitter = form.querySelector<HTMLButtonElement>('button[type="submit"]')
    if (!submitter) return
    window.setTimeout(() => { submitter.disabled = true }, 0)
  })
}

function initPlayerRows(): void {
  const container = document.querySelector<HTMLElement>('[data-player-rows]')
  const add = document.querySelector<HTMLButtonElement>('[data-add-player]')
  if (!container || !add) return

  const MAX_PLAYERS = 20
  const suggestEndpoint = container.dataset.playerSuggestUrl ?? '/players/suggest'
  let rowSeq = 0
  const knownBoxes = Array.from(document.querySelectorAll<HTMLInputElement>('[data-known-player]'))
  const normalise = (value: string | null | undefined): string => (value ?? '').trim().toLowerCase()

  const rows = (): HTMLElement[] => Array.from(container.querySelectorAll<HTMLElement>('[data-player-row]'))
  const nameInput = (row: HTMLElement): HTMLInputElement | null =>
    row.querySelector<HTMLInputElement>('input[name="player_name"]')
  const rowNamed = (name: string): HTMLElement | undefined =>
    rows().find((row) => normalise(nameInput(row)?.value) === normalise(name))

  const renumber = () => {
    container.querySelectorAll<HTMLElement>('[data-player-row]').forEach((row, index) => {
      const label = row.querySelector<HTMLElement>('.player-index')
      if (label) label.textContent = String(index + 1)
      row.querySelectorAll<HTMLInputElement>('input[name="player_winner"], input[name="player_first"]').forEach((input) => {
        input.value = String(index)
      })
    })
  }

  // One box per familiar name: ticked while a player row carries that name.
  const syncKnown = () => {
    knownBoxes.forEach((box) => {
      box.checked = Boolean(rowNamed(box.value))
    })
  }

  // Autocomplete for one row: fetches /players/suggest, supports keyboard and
  // mouse selection, and quietly falls back to free text if the request fails.
  const setupAutocomplete = (input: HTMLInputElement): void => {
    const listId = input.getAttribute('aria-controls')
    const list = listId ? document.getElementById(listId) : null
    if (!(list instanceof HTMLUListElement)) return

    let items: PlayerSuggestion[] = []
    let active = -1
    let requestSeq = 0
    let controller: AbortController | undefined

    const close = () => {
      list.hidden = true
      list.replaceChildren()
      items = []
      active = -1
      input.setAttribute('aria-expanded', 'false')
      input.removeAttribute('aria-activedescendant')
    }

    const syncActive = () => {
      Array.from(list.children).forEach((child, index) => {
        child.setAttribute('aria-selected', String(index === active))
      })
      if (active >= 0 && active < items.length) {
        input.setAttribute('aria-activedescendant', `${list.id}-opt-${active}`)
        list.children[active]?.scrollIntoView({ block: 'nearest' })
      } else {
        input.removeAttribute('aria-activedescendant')
      }
    }

    const choose = (index: number) => {
      const suggestion = items[index]
      if (!suggestion) return
      input.value = suggestion.name
      close()
      syncKnown()
      input.dispatchEvent(new Event('change', { bubbles: true }))
    }

    const render = () => {
      if (items.length === 0) {
        close()
        return
      }
      const fragment = document.createDocumentFragment()
      items.forEach((suggestion, index) => {
        const option = document.createElement('li')
        option.className = 'ac-option'
        option.id = `${list.id}-opt-${index}`
        option.setAttribute('role', 'option')
        option.setAttribute('aria-selected', String(index === active))

        const name = document.createElement('span')
        name.className = 'ac-option-name'
        name.textContent = suggestion.name
        const meta = document.createElement('span')
        meta.className = 'ac-option-meta'
        meta.textContent = suggestionMeta(suggestion)
        option.append(name, meta)

        option.addEventListener('pointerdown', (event) => {
          event.preventDefault()
          choose(index)
        })
        option.addEventListener('click', (event) => {
          event.preventDefault()
          if (!list.hidden) choose(index)
        })
        fragment.appendChild(option)
      })
      list.replaceChildren(fragment)
      list.hidden = false
      input.setAttribute('aria-expanded', 'true')
      syncActive()
    }

    const fetchSuggestions = async (query: string): Promise<void> => {
      const request = ++requestSeq
      controller?.abort()
      controller = new AbortController()
      try {
        const response = await fetch(`${suggestEndpoint}?q=${encodeURIComponent(query)}`, {
          headers: { Accept: 'application/json' },
          signal: controller.signal,
        })
        if (!response.ok) throw new Error(`HTTP ${response.status}`)
        const payload = (await response.json()) as { players?: PlayerSuggestion[] }
        if (request !== requestSeq) return
        items = Array.isArray(payload.players) ? payload.players.slice(0, 10) : []
        active = -1
        if (document.activeElement === input) render()
        else close()
      } catch (error) {
        if ((error as DOMException).name === 'AbortError') return
        if (request !== requestSeq) return
        // Free text still works when the lookup is unavailable.
        close()
      }
    }

    const debouncedFetch = debounce((query: string) => {
      void fetchSuggestions(query)
    }, 150)

    input.addEventListener('input', () => {
      syncKnown()
      active = -1
      debouncedFetch(input.value.trim())
    })
    input.addEventListener('focus', () => {
      void fetchSuggestions(input.value.trim())
    })
    input.addEventListener('blur', close)
    input.addEventListener('keydown', (event) => {
      if (event.key === 'ArrowDown') {
        if (list.hidden) {
          event.preventDefault()
          void fetchSuggestions(input.value.trim())
          return
        }
        if (items.length === 0) return
        event.preventDefault()
        active = nextOptionIndex(active, items.length, 1)
        syncActive()
      } else if (event.key === 'ArrowUp') {
        if (list.hidden || items.length === 0) return
        event.preventDefault()
        active = nextOptionIndex(active, items.length, -1)
        syncActive()
      } else if (event.key === 'Enter') {
        if (!list.hidden && active >= 0 && active < items.length) {
          event.preventDefault()
          choose(active)
        }
      } else if (event.key === 'Escape') {
        if (!list.hidden) {
          event.preventDefault()
          close()
        }
      } else if (event.key === 'Tab') {
        close()
      }
    })
  }

  const createRow = (name = ''): HTMLElement => {
    const row = document.createElement('div')
    row.className = 'player-row'
    row.dataset.playerRow = ''
    const uid = `player-name-new-${++rowSeq}`
    row.innerHTML = `
      <span class="player-index"></span>
      <div class="field ac-field">
        <label class="sr-only" for="${uid}">Player name</label>
        <input id="${uid}" type="text" name="player_name" placeholder="Player name" autocomplete="off" role="combobox" aria-autocomplete="list" aria-haspopup="listbox" aria-expanded="false" aria-controls="${uid}-list" data-player-autocomplete>
        <ul class="ac-list" id="${uid}-list" role="listbox" aria-label="Saved players" hidden></ul>
      </div>
      <label class="field field--score"><span class="sr-only">Score</span><input type="text" name="player_score" placeholder="Score"></label>
      <label class="check check--inline"><input type="checkbox" name="player_winner" value=""><span>Won</span></label>
      <label class="check check--inline"><input type="checkbox" name="player_first" value=""><span>First time</span></label>
      <button class="icon-button icon-button--danger" type="button" data-remove-player aria-label="Remove player"><svg><use href="#i-close"/></svg></button>`
    const input = nameInput(row)
    if (input) {
      input.value = name
      setupAutocomplete(input)
    }
    container.appendChild(row)
    renumber()
    return row
  }

  const removeRow = (row: HTMLElement) => {
    row.remove()
    renumber()
    syncKnown()
  }

  add.addEventListener('click', () => {
    if (rows().length >= MAX_PLAYERS) return
    const row = createRow()
    nameInput(row)?.focus()
    syncKnown()
  })

  container.addEventListener('click', (event) => {
    const button = (event.target as HTMLElement).closest('[data-remove-player]')
    if (!button) return
    const current = rows()
    if (current.length <= 1) {
      current.forEach((row) => {
        row.querySelectorAll<HTMLInputElement>('input').forEach((input) => {
          if (input.type === 'checkbox') input.checked = false
          else input.value = ''
        })
        delete row.dataset.knownName
      })
      syncKnown()
      return
    }
    const row = button.closest<HTMLElement>('[data-player-row]')
    if (row) removeRow(row)
  })

  knownBoxes.forEach((box) => {
    box.addEventListener('change', () => {
      const name = box.value.trim()
      const match = rowNamed(name)
      if (box.checked) {
        if (match) return
        if (rows().length >= MAX_PLAYERS) {
          box.checked = false
          return
        }
        const row = createRow(name)
        row.dataset.knownName = name
        return
      }
      if (!match || !match.dataset.knownName) return
      const untouched = (match.querySelector<HTMLInputElement>('input[name="player_score"]')?.value.trim() ?? '') === '' &&
        !Array.from(match.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')).some((input) => input.checked)
      // A row with a score or a ticked box stays; keep the chip on so the
      // checkbox never disagrees with the row still on screen.
      if (untouched) removeRow(match)
      else box.checked = true
    })
  })

  rows().forEach((row) => {
    const input = nameInput(row)
    if (input) setupAutocomplete(input)
  })
  renumber()
  syncKnown()
}

interface SyncStatus {
  status: string
  running: boolean
  phase?: string
  collection_count?: number
  things_count?: number
  plays_count?: number
  error?: string
}

function initSyncStatus(): void {
  const box = document.querySelector<HTMLElement>('[data-sync-status]')
  if (!box || box.dataset.running !== 'true') return
  const pill = box.querySelector<HTMLElement>('[data-sync-pill]')
  const detail = box.querySelector<HTMLElement>('[data-sync-detail]')

  const poll = async (): Promise<void> => {
    try {
      const response = await fetch('/settings/sync/status', { headers: { Accept: 'application/json' } })
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const status = (await response.json()) as SyncStatus
      if (pill) {
        pill.textContent = status.status
        pill.dataset.state = status.status
      }
      if (detail) {
        const parts = [
          status.phase ? `Phase: ${status.phase}` : '',
          `${status.collection_count ?? 0} collection`,
          `${status.things_count ?? 0} enriched`,
          `${status.plays_count ?? 0} plays`,
          status.error ?? '',
        ].filter(Boolean)
        detail.textContent = parts.join(' · ')
      }
      if (status.running) {
        window.setTimeout(() => void poll(), 4000)
      } else {
        box.dataset.running = 'false'
        window.setTimeout(() => window.location.reload(), 1200)
      }
    } catch {
      if (pill) {
        pill.textContent = 'Retrying'
        pill.dataset.state = 'retrying'
      }
      if (detail) detail.textContent = 'Connection lost, retrying…'
      window.setTimeout(() => void poll(), 8000)
    }
  }

  window.setTimeout(() => void poll(), 2500)
}

function initAnalytics(): void {
  document.addEventListener('submit', (event) => {
    if (event.defaultPrevented) return
    const form = event.target as HTMLFormElement
    if (form.matches('[data-play-form]')) {
      track('play_submitted', { mode: form.dataset.playMode ?? 'create' })
    }
    if (form.matches('[data-sync-form]')) {
      track('sync_started')
    }
  })
}

export function init(): void {
  initTheme()
  initToast()
  initConfirmations()
  initAnalytics()
  initCopy()
  initFilters()
  initPlayerRows()
  initPlaySubmitGuard()
  initSyncStatus()
}
