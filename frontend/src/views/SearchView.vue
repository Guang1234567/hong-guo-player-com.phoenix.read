<script setup lang="ts">
import { ref, watch, onMounted, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, type HotSearch, type SeriesSummary } from '@/api/client'
import { libraryStore } from '@/stores/history'
import DramaCard from '@/components/DramaCard.vue'
import { Flame, Search } from 'lucide-vue-next'

defineOptions({ name: 'SearchView' })

const route = useRoute()
const router = useRouter()

const filterChoices = [
  { label: '全部', value: '' },
  { label: '真人剧', value: 'content_type_short_play' },
  { label: '漫剧', value: 'content_type_dynamic_comic' },
  { label: 'AI剧', value: 'content_type_ai_dynamic_comic' },
  { label: '影视剧', value: 'content_type_long_video' },
]

const currentQuery = ref('')
const activeFilter = ref('')
const items = ref<SeriesSummary[]>([])
const cursor = ref('')
const hasMore = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const error = ref('')
// 连续两页去重后无新增，视为上游结果已耗尽（匿名接口会假报 has_more）。
let emptyRounds = 0

const hot = ref<HotSearch | null>(null)
const hotLoading = ref(false)

const sentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null

async function loadHot() {
  if (hot.value) return
  hotLoading.value = true
  try {
    hot.value = await api.hotSearch()
  } catch {
    // optional
  } finally {
    hotLoading.value = false
  }
}

async function runSearch(q: string, reset = true) {
  const kw = q.trim()
  currentQuery.value = kw
  if (!kw) {
    items.value = []
    error.value = ''
    await loadHot()
    return
  }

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
    const page = await api.search(kw, {
      cursor: reset ? '' : cursor.value,
      filters: activeFilter.value ? [activeFilter.value] : undefined,
    })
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
    // 连续两页去重后无新增即视为耗尽，兜底上游匿名接口假报 has_more。
    hasMore.value = Boolean(page.has_more && page.cursor && emptyRounds < 2)
  } catch (e: any) {
    error.value = e?.message || '搜索失败'
  } finally {
    loading.value = false
    loadingMore.value = false
  }
}

function maybeLoadMore() {
  if (!hasMore.value || loadingMore.value || loading.value || !items.value.length) return
  runSearch(currentQuery.value, false)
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

function pickFilter(val: string) {
  activeFilter.value = val
  if (currentQuery.value) {
    runSearch(currentQuery.value, true)
  }
}

function goSearch(term: string) {
  libraryStore.addSearchTerm(term)
  router.push({ path: '/search', query: { q: term } })
}

watch(
  () => route.query.q,
  (val) => {
    runSearch(typeof val === 'string' ? val : '', true)
  },
  { immediate: true },
)

onMounted(() => {
  if (!currentQuery.value) loadHot()
})
</script>

<template>
  <div class="container page">
    <template v-if="currentQuery">
      <div class="search-head">
        <h1 class="page-title">「{{ currentQuery }}」的搜索结果</h1>
        <div class="chip-bar">
          <button
            v-for="f in filterChoices"
            :key="f.value"
            class="chip"
            :class="{ active: activeFilter === f.value }"
            @click="pickFilter(f.value)"
          >
            {{ f.label }}
          </button>
        </div>
      </div>

      <div v-if="loading" class="skeleton-grid">
        <div v-for="n in 12" :key="n" class="skeleton-card">
          <div class="skeleton-poster" />
          <div class="skeleton-line" />
        </div>
      </div>

      <div v-else-if="error && !items.length" class="state-box">
        <p>{{ error }}</p>
        <button class="btn btn-primary" @click="runSearch(currentQuery, true)">重试</button>
      </div>

      <div v-else-if="!items.length" class="state-box">
        <p>没有找到与「{{ currentQuery }}」相关的短剧</p>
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
            :subtitle="item.description"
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
    </template>

    <template v-else>
      <div v-if="hot?.guesses?.length" class="hot-block">
        <h2 class="block-title">猜你想搜</h2>
        <div class="chip-bar">
          <button
            v-for="g in hot.guesses"
            :key="g.series_id || g.title"
            class="chip"
            @click="g.series_id ? router.push(`/watch/${g.series_id}`) : goSearch(g.title)"
          >
            <Search :size="12" style="margin-right: 4px; vertical-align: -1px" />
            {{ g.title }}
          </button>
        </div>
      </div>

      <div v-if="hotLoading" class="state-box">正在加载热搜榜…</div>

      <div v-else-if="hot?.boards?.length" class="boards-grid">
        <section v-for="board in hot.boards" :key="board.name" class="board-card">
          <h3 class="board-title">
            <Flame :size="16" class="flame" />
            {{ board.name }}
          </h3>

          <div v-if="board.items?.length" class="board-list">
            <RouterLink
              v-for="it in board.items"
              :key="it.series_id"
              :to="`/watch/${it.series_id}`"
              class="hot-row"
            >
              <span class="hot-pos" :class="{ top: it.position <= 3 }">{{ it.position }}</span>
              <span class="hot-name">{{ it.title }}</span>
              <span v-if="it.tag" class="hot-tag">{{ it.tag }}</span>
              <span class="hot-score">{{ it.search_score || it.heat }}</span>
            </RouterLink>
          </div>

          <div v-else-if="board.topics?.length" class="board-list">
            <button
              v-for="(tp, idx) in board.topics"
              :key="tp.id || idx"
              type="button"
              class="hot-row"
              @click="goSearch(tp.query || tp.title)"
            >
              <span class="hot-pos" :class="{ top: idx < 3 }">{{ idx + 1 }}</span>
              <span class="hot-name">{{ tp.title }}</span>
              <span class="hot-score">{{ tp.heat }}</span>
            </button>
          </div>
        </section>
      </div>
    </template>
  </div>
</template>

<style scoped>
.search-head {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 20px;
}

.page-title {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
}

.hot-block {
  margin-bottom: 26px;
}

.block-title {
  margin: 0 0 12px;
  font-size: 16px;
  font-weight: 600;
}

.boards-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(310px, 1fr));
  gap: 16px;
}

.board-card {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  padding: 16px;
}

.board-title {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 12px;
  font-size: 15px;
  font-weight: 600;
}

.flame {
  color: var(--accent);
}

.board-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.hot-row {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 8px;
  border-radius: var(--radius-sm);
  font-size: 13px;
  text-align: left;
  transition: background-color 0.15s;
}

.hot-row:hover {
  background: var(--bg-surface);
}

.hot-pos {
  width: 20px;
  font-weight: 700;
  color: var(--text-muted);
  text-align: center;
  flex-shrink: 0;
}

.hot-pos.top {
  color: var(--accent);
}

.hot-name {
  flex: 1;
  min-width: 0;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.hot-tag {
  font-size: 11px;
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--accent-soft);
  color: var(--accent);
  flex-shrink: 0;
}

.hot-score {
  font-size: 12px;
  color: var(--text-muted);
  flex-shrink: 0;
}

.list-sentinel {
  height: 1px;
}

.list-footer {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 44px;
  padding: 16px 0 8px;
}

.list-end {
  color: var(--text-muted);
  font-size: 13px;
  letter-spacing: 0.02em;
}

.list-spinner {
  width: 22px;
  height: 22px;
  border: 2px solid var(--border);
  border-top-color: var(--accent);
  border-radius: 50%;
  animation: list-spin 0.8s linear infinite;
}

@keyframes list-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
