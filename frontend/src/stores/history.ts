import { reactive } from 'vue'

export interface HistoryRecord {
  seriesId: string
  title: string
  coverUrl?: string
  episodeId: string
  episodeNumber: number
  totalEpisodes?: number
  position: number
  duration?: number
  updatedAt: number
}

export interface FavoriteRecord {
  seriesId: string
  title: string
  coverUrl?: string
  episodeCount?: number
  addedAt: number
}

const HISTORY_KEY = 'ohg_watch_history_v1'
const FAVORITES_KEY = 'ohg_favorites_v1'
const SEARCH_KEY = 'ohg_search_history_v1'

function loadJSON<T>(key: string, fallback: T): T {
  try {
    const raw = localStorage.getItem(key)
    return raw ? (JSON.parse(raw) as T) : fallback
  } catch {
    return fallback
  }
}

function saveJSON(key: string, value: unknown) {
  try {
    localStorage.setItem(key, JSON.stringify(value))
  } catch {
    // ignore quota errors
  }
}

export const libraryStore = reactive({
  history: loadJSON<HistoryRecord[]>(HISTORY_KEY, []),
  favorites: loadJSON<FavoriteRecord[]>(FAVORITES_KEY, []),
  searchHistory: loadJSON<string[]>(SEARCH_KEY, []),

  recordWatch(item: Omit<HistoryRecord, 'updatedAt'>) {
    const idx = this.history.findIndex((h) => h.seriesId === item.seriesId)
    const entry: HistoryRecord = { ...item, updatedAt: Date.now() }
    if (idx >= 0) {
      this.history.splice(idx, 1)
    }
    this.history.unshift(entry)
    if (this.history.length > 100) {
      this.history.length = 100
    }
    saveJSON(HISTORY_KEY, this.history)
  },

  getWatchProgress(seriesId: string): HistoryRecord | undefined {
    return this.history.find((h) => h.seriesId === seriesId)
  },

  removeHistory(seriesId: string) {
    this.history = this.history.filter((h) => h.seriesId !== seriesId)
    saveJSON(HISTORY_KEY, this.history)
  },

  clearHistory() {
    this.history = []
    saveJSON(HISTORY_KEY, this.history)
  },

  isFavorite(seriesId: string): boolean {
    return this.favorites.some((f) => f.seriesId === seriesId)
  },

  toggleFavorite(item: Omit<FavoriteRecord, 'addedAt'>): boolean {
    const idx = this.favorites.findIndex((f) => f.seriesId === item.seriesId)
    if (idx >= 0) {
      this.favorites.splice(idx, 1)
      saveJSON(FAVORITES_KEY, this.favorites)
      return false
    }
    this.favorites.unshift({ ...item, addedAt: Date.now() })
    saveJSON(FAVORITES_KEY, this.favorites)
    return true
  },

  addSearchTerm(term: string) {
    const t = term.trim()
    if (!t) return
    this.searchHistory = [t, ...this.searchHistory.filter((x) => x !== t)].slice(0, 12)
    saveJSON(SEARCH_KEY, this.searchHistory)
  },

  clearSearchHistory() {
    this.searchHistory = []
    saveJSON(SEARCH_KEY, this.searchHistory)
  },
})
