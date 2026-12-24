<script setup lang="ts">
import { ref, reactive, watch, onMounted, onBeforeUnmount } from 'vue'
import { api, type FilterRow, type SeriesSummary } from '@/api/client'
import DramaCard from '@/components/DramaCard.vue'

defineOptions({ name: 'FilterView' })

const rows = ref<FilterRow[]>([])
const selections = reactive<Record<string, string[]>>({})
const expandedRows = reactive<Record<string, boolean>>({})
const COLLAPSE_LIMIT = 12
const items = ref<SeriesSummary[]>([])

function visibleOptions(row: FilterRow) {
  if (expandedRows[row.key] || row.options.length <= COLLAPSE_LIMIT) {
    return row.options
  }
  const selected = new Set(selections[row.key] || [])
  const head = row.options.slice(0, COLLAPSE_LIMIT)
  // Always keep currently selected option visible even when collapsed
  for (const opt of row.options.slice(COLLAPSE_LIMIT)) {
    if (selected.has(opt.value)) {
      head.push(opt)
    }
  }
  return head
}
const cursor = ref('')
const hasMore = ref(false)
const panelLoading = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const error = ref('')
const sentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null
let emptyRounds = 0

async function loadPanel(genre = '') {
  panelLoading.value = true
  try {
    const res = await api.filterPanel(genre)
    rows.value = res.rows || []
  } catch (e: any) {
    error.value = e?.message || '筛选项加载失败'
  } finally {
    panelLoading.value = false
  }
}

function buildPayload(): Record<string, string[]> {
  const out: Record<string, string[]> = {}
  for (const [k, vals] of Object.entries(selections)) {
    const clean = vals.filter((v) => v !== '')
    if (clean.length) out[k] = clean
  }
  return out
}

async function loadItems(reset = true) {
  if (reset) {
    loading.value = true
    error.value = ''
    items.value = []
    cursor.value = ''
    emptyRounds = 0
  } else {
    loadingMore.value = true
  }
  try {
    const page = await api.shortFilter(buildPayload(), reset ? '' : cursor.value)
    const incoming = page.items || []
    if (reset) {
      items.value = incoming
    } else {
      const seen = new Set(items.value.map((i) => i.id))
      const fresh = incoming.filter((i) => !seen.has(i.id))
      items.value.push(...fresh)
      emptyRounds = fresh.length === 0 ? emptyRounds + 1 : 0
    }
    cursor.value = page.cursor || ''
    hasMore.value = Boolean(page.has_more && page.cursor && emptyRounds < 2)
  } catch (e: any) {
    error.value = e?.message || '筛选结果加载失败'
  } finally {
    loading.value = false
    loadingMore.value = false
  }
}

async function pickOption(rowKey: string, val: string) {
  if (rowKey === 'genre') {
    for (const k of Object.keys(selections)) {
      delete selections[k]
    }
    if (val) selections.genre = [val]
    await loadPanel(val)
    await loadItems(true)
    return
  }
  if (!val) {
    delete selections[rowKey]
  } else {
    selections[rowKey] = [val]
  }
  await loadItems(true)
}

function isSelected(rowKey: string, val: string): boolean {
  const cur = selections[rowKey] || []
  if (!val) return cur.length === 0
  return cur.includes(val)
}

function maybeLoadMore() {
  if (!hasMore.value || loadingMore.value || loading.value || !items.value.length) return
  loadItems(false)
}

function ensureObserver() {
  if (!sentinel.value) return
  observer?.disconnect()
  observer = new IntersectionObserver(
    (entries) => {
      if (entries.some((en) => en.isIntersecting)) maybeLoadMore()
    },
    { root: null, rootMargin: '240px 0px', threshold: 0 },
  )
  observer.observe(sentinel.value)
}

watch(sentinel, ensureObserver)
onMounted(ensureObserver)
onBeforeUnmount(() => {
  observer?.disconnect()
  observer = null
})

onMounted(async () => {
  await loadPanel('')
  await loadItems(true)
})
</script>

<template>
  <div class="container page">
    <h1 class="page-title">短剧筛选</h1>

    <div class="filter-panel" v-if="rows.length">
      <div v-for="row in rows" :key="row.key" class="filter-row">
        <div class="row-label">{{ row.name }}</div>
        <div class="row-options">
          <button
            class="opt-btn"
            :class="{ active: isSelected(row.key, '') }"
            @click="pickOption(row.key, '')"
          >
            全部
          </button>
          <button
            v-for="opt in visibleOptions(row)"
            :key="opt.value"
            class="opt-btn"
            :class="{ active: isSelected(row.key, opt.value) }"
            @click="pickOption(row.key, opt.value)"
          >
            {{ opt.name }}
          </button>
          <button
            v-if="row.options.length > COLLAPSE_LIMIT"
            class="opt-btn opt-toggle"
            @click="expandedRows[row.key] = !expandedRows[row.key]"
          >
            {{ expandedRows[row.key] ? '收起' : `展开全部 (${row.options.length})` }}
          </button>
        </div>
      </div>
    </div>

    <div v-if="loading || (panelLoading && !items.length)" class="skeleton-grid">
      <div v-for="n in 12" :key="n" class="skeleton-card">
        <div class="skeleton-poster" />
        <div class="skeleton-line" />
      </div>
    </div>

    <div v-else-if="error && !items.length" class="state-box">
      <p>{{ error }}</p>
      <button class="btn btn-primary" @click="loadItems(true)">重试</button>
    </div>

    <template v-else>
      <div class="drama-grid">
        <DramaCard
          v-for="item in items"
          :key="item.id"
          :id="item.id"
          :title="item.title"
          :cover-url="item.cover_url"
          :episode-count="item.episode_count"
          :subtitle="item.category || item.description"
        />
      </div>

      <div ref="sentinel" class="list-sentinel" />

      <div v-if="loadingMore" class="list-footer">
        <span class="list-spinner" aria-label="加载中" />
      </div>
      <div v-else-if="!hasMore && items.length" class="list-footer list-end">
        ------- 没有更多了 -------
      </div>
    </template>
  </div>
</template>

<style scoped>
.page-title {
  margin: 0 0 16px;
  font-size: 22px;
  font-weight: 700;
}

.filter-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px 16px;
  margin-bottom: 22px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
}

.filter-row {
  display: flex;
  align-items: flex-start;
  gap: 12px;
}

.row-label {
  width: 68px;
  padding-top: 5px;
  font-size: 13px;
  color: var(--text-muted);
  flex-shrink: 0;
}

.row-options {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  flex: 1;
}

.opt-btn {
  padding: 4px 11px;
  border-radius: 6px;
  font-size: 13px;
  color: var(--text-secondary);
  transition: background-color 0.15s, color 0.15s;
}

.opt-btn:hover {
  color: var(--text);
  background: var(--bg-surface);
}

.opt-btn.active {
  color: #fff;
  background: var(--accent);
  font-weight: 500;
}

.opt-toggle {
  color: var(--accent);
  background: var(--accent-soft);
}

.opt-toggle:hover {
  color: #fff;
  background: var(--accent);
}

@media (max-width: 640px) {
  .filter-panel {
    padding: 10px 12px;
    gap: 8px;
  }
  .filter-row {
    align-items: center;
    gap: 8px;
  }
  .row-label {
    width: 58px;
    padding-top: 0;
    font-size: 12px;
  }
  .row-options {
    flex-wrap: nowrap;
    overflow-x: auto;
    scrollbar-width: none;
    -ms-overflow-style: none;
    -webkit-overflow-scrolling: touch;
  }
  .row-options::-webkit-scrollbar {
    display: none;
  }
  .opt-btn {
    flex-shrink: 0;
    white-space: nowrap;
  }
}
</style>
