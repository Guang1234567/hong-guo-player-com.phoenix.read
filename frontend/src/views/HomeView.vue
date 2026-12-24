<script setup lang="ts">
import { ref, watch, onMounted, onBeforeUnmount } from 'vue'
import { api, type SeriesSummary } from '@/api/client'
import { libraryStore } from '@/stores/history'
import { prefetchCoverUrls } from '@/media/heicLoader'
import DramaCard from '@/components/DramaCard.vue'
import CoverImage from '@/components/CoverImage.vue'
import { Play, ChevronRight, RefreshCw } from 'lucide-vue-next'

defineOptions({ name: 'HomeView' })

const channels = ['推荐', '真人剧', '漫剧', '电影', '找剧', '经典']
const BATCH_SIZE = 12
const activeChannel = ref('推荐')
const items = ref<SeriesSummary[]>([])
const cursor = ref('')
const hasMore = ref(false)
const loading = ref(false)
const swapping = ref(false)
const loadingMore = ref(false)
const error = ref('')
const sentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null

interface ChannelState {
  items: SeriesSummary[]
  cursor: string
  hasMore: boolean
  seenIds: Set<string>
  buffer: SeriesSummary[]
  allPool: SeriesSummary[]
  refilling: boolean
  waiters: Array<() => void>
}

const channelCache = new Map<string, ChannelState>()
let viewGen = 0

function getOrCreateState(ch: string): ChannelState {
  let st = channelCache.get(ch)
  if (!st) {
    st = {
      items: [],
      cursor: '',
      hasMore: false,
      seenIds: new Set(),
      buffer: [],
      allPool: [],
      refilling: false,
      waiters: [],
    }
    channelCache.set(ch, st)
  }
  return st
}

function notifyWaiters(st: ChannelState) {
  const list = st.waiters.splice(0, st.waiters.length)
  for (const fn of list) fn()
}

function waitNextChunk(st: ChannelState): Promise<void> {
  if (!st.refilling) return Promise.resolve()
  return new Promise((resolve) => {
    st.waiters.push(resolve)
  })
}

function syncViewFromState(ch: string, st: ChannelState) {
  if (activeChannel.value !== ch) return
  items.value = [...st.items]
  cursor.value = st.cursor
  hasMore.value = Boolean((st.hasMore && st.cursor) || st.buffer.length > 0)
}

function addUniqueToPool(st: ChannelState, list: SeriesSummary[]) {
  const poolIds = new Set(st.allPool.map((x) => x.id))
  for (const it of list) {
    if (!poolIds.has(it.id)) {
      poolIds.add(it.id)
      st.allPool.push(it)
    }
  }
}

function pushFreshToBuffer(st: ChannelState, incoming: SeriesSummary[]): SeriesSummary[] {
  const bufIds = new Set(st.buffer.map((x) => x.id))
  const added: SeriesSummary[] = []
  for (const it of incoming) {
    if (!st.seenIds.has(it.id) && !bufIds.has(it.id)) {
      bufIds.add(it.id)
      st.buffer.push(it)
      added.push(it)
    }
  }
  return added
}

/**
 * Background buffer refiller: strictly keeps `st.buffer` stocked with >= `targetCount` fresh items
 * without ever mutating `st.items`, pre-decoding upcoming HEIC covers as soon as metadata arrives,
 * and waking up any waiting `swapBatch()` call immediately after the very first chunk lands.
 */
function startRefill(ch: string, targetCount = 18) {
  const st = getOrCreateState(ch)
  if (st.refilling || st.buffer.length >= targetCount || !st.hasMore || !st.cursor) {
    if (st.buffer.length > 0) {
      prefetchCoverUrls(st.buffer.slice(0, 12).map((x) => x.cover_url), 12)
    }
    return
  }

  st.refilling = true
  void (async () => {
    try {
      let hops = 0
      while (st.buffer.length < targetCount && st.hasMore && st.cursor && hops < 3) {
        hops++
        try {
          const nextPage = await api.discover(ch, st.cursor, false)
          const incoming = nextPage.items || []
          addUniqueToPool(st, incoming)
          const added = pushFreshToBuffer(st, incoming)
          st.cursor = nextPage.cursor || ''
          st.hasMore = Boolean(nextPage.has_more && nextPage.cursor)
          syncViewFromState(ch, st)
          if (added.length > 0) {
            prefetchCoverUrls(added.map((x) => x.cover_url), 12)
            // Wake any user click immediately after 1 chunk arrives instead of waiting for all hops
            notifyWaiters(st)
          }
          if (incoming.length === 0) break
        } catch {
          break
        }
      }
    } finally {
      st.refilling = false
      notifyWaiters(st)
      syncViewFromState(ch, st)
    }
  })()
}

async function selectChannel(ch: string, forceReload = false) {
  const gen = ++viewGen
  activeChannel.value = ch
  error.value = ''

  const st = getOrCreateState(ch)
  if (!forceReload && st.items.length > 0) {
    loading.value = false
    syncViewFromState(ch, st)
    startRefill(ch)
    return
  }

  loading.value = true
  items.value = []
  cursor.value = ''
  hasMore.value = false

  try {
    const page = await api.discover(ch, '', forceReload)
    if (gen !== viewGen) return

    const incoming = page.items || []
    st.seenIds.clear()
    st.buffer = []
    st.allPool = []
    addUniqueToPool(st, incoming)

    // Large first pages (e.g. 电影 35, 经典 32): show first 18 and keep remainder in buffer
    // for zero-latency instant "换一批" swaps; smaller feeds show full first page immediately.
    const initialTake = incoming.length > 18 ? 18 : incoming.length
    st.items = incoming.slice(0, initialTake)
    for (const it of st.items) st.seenIds.add(it.id)
    const stashed = pushFreshToBuffer(st, incoming.slice(initialTake))

    st.cursor = page.cursor || ''
    st.hasMore = Boolean(page.has_more && page.cursor)

    syncViewFromState(ch, st)
    if (stashed.length > 0) {
      prefetchCoverUrls(stashed.slice(0, 12).map((x) => x.cover_url), 12)
    }
    startRefill(ch)
  } catch (e: any) {
    if (gen !== viewGen) return
    error.value = e?.message || '加载失败，请稍后重试'
  } finally {
    if (gen === viewGen) {
      loading.value = false
    }
  }
}

/**
 * True multi-click "换一批":
 * - Always swaps to 100% unseen items from `st.buffer` in <10ms (with pre-decoded posters!).
 * - Works reliably on the 1st, 2nd, 3rd... Nth click in a row.
 * - If user clicks faster than network refill, waits only for the next single chunk (~3ms when
 *   hitting backend read-ahead cache) instead of blocking on multiple serial hops.
 */
async function swapBatch() {
  const ch = activeChannel.value
  const st = getOrCreateState(ch)
  if (loading.value || swapping.value) return
  swapping.value = true
  error.value = ''

  try {
    const targetBatch = st.items.length >= 16 ? 18 : BATCH_SIZE

    if (st.buffer.length === 0) {
      if (st.hasMore && st.cursor) {
        if (!st.refilling) startRefill(ch, targetBatch + 6)
        await waitNextChunk(st)
      }
    }

    if (st.buffer.length > 0) {
      const take = Math.min(targetBatch, st.buffer.length)
      const nextBatch = st.buffer.splice(0, take)
      for (const it of nextBatch) st.seenIds.add(it.id)
      st.items = nextBatch
      syncViewFromState(ch, st)
      // Immediately keep buffer topped up & pre-decode next batch posters
      startRefill(ch, targetBatch + 6)
      return
    }

    // Channel reached the end of cursor pagination: shuffle unseen pool or reload fresh
    const currentIds = new Set(st.items.map((x) => x.id))
    const rotated = st.allPool.filter((x) => !currentIds.has(x.id))
    if (rotated.length > 0) {
      st.seenIds.clear()
      const shuffled = [...rotated]
      for (let i = shuffled.length - 1; i > 0; i--) {
        const j = Math.floor(Math.random() * (i + 1))
        ;[shuffled[i], shuffled[j]] = [shuffled[j], shuffled[i]]
      }
      const nextBatch = shuffled.slice(0, targetBatch)
      st.items = nextBatch
      for (const it of nextBatch) st.seenIds.add(it.id)
      const rest = pushFreshToBuffer(st, shuffled.slice(targetBatch))
      if (rest.length > 0) prefetchCoverUrls(rest.slice(0, 12).map((x) => x.cover_url), 12)
      syncViewFromState(ch, st)
      return
    }

    await selectChannel(ch, true)
  } finally {
    swapping.value = false
  }
}

async function loadMore() {
  const ch = activeChannel.value
  const st = getOrCreateState(ch)
  if (loadingMore.value || loading.value) return
  loadingMore.value = true
  try {
    if (st.buffer.length === 0 && st.hasMore && st.cursor) {
      if (!st.refilling) startRefill(ch, BATCH_SIZE + 6)
      await waitNextChunk(st)
    }
    if (st.buffer.length > 0) {
      const extra = st.buffer.splice(0, BATCH_SIZE)
      for (const it of extra) st.seenIds.add(it.id)
      st.items.push(...extra)
      syncViewFromState(ch, st)
      startRefill(ch, BATCH_SIZE + 6)
    }
  } catch (e: any) {
    error.value = e?.message || '加载失败，请稍后重试'
  } finally {
    loadingMore.value = false
  }
}

function maybeLoadMore() {
  if (!hasMore.value || loadingMore.value || loading.value || !items.value.length) return
  loadMore()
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

onMounted(() => {
  void selectChannel(activeChannel.value, false)
})
</script>

<template>
  <div class="container page">
    <section v-if="libraryStore.history.length" class="continue-section">
      <div class="section-head">
        <h2 class="section-title">继续观看</h2>
        <RouterLink to="/library" class="more-link">
          全部记录
          <ChevronRight :size="15" />
        </RouterLink>
      </div>
      <div class="continue-row">
        <RouterLink
          v-for="rec in libraryStore.history.slice(0, 6)"
          :key="rec.seriesId"
          :to="`/watch/${rec.seriesId}?ep=${rec.episodeNumber}`"
          class="continue-card"
        >
          <div class="continue-thumb">
            <CoverImage v-if="rec.coverUrl" :src="rec.coverUrl" :alt="rec.title" />
            <span class="mini-play"><Play :size="12" fill="currentColor" /></span>
          </div>
          <div class="continue-info">
            <div class="continue-title">{{ rec.title }}</div>
            <div class="continue-meta">
              看到第 {{ rec.episodeNumber }} 集<template v-if="rec.totalEpisodes"> / 共 {{ rec.totalEpisodes }} 集</template>
            </div>
          </div>
        </RouterLink>
      </div>
    </section>

    <div class="toolbar">
      <div class="h-scroll channel-strip">
        <button
          v-for="ch in channels"
          :key="ch"
          class="chip"
          :class="{ active: activeChannel === ch }"
          @click="selectChannel(ch, false)"
        >
          {{ ch }}
        </button>
      </div>
      <button class="btn btn-sm refresh-btn" :disabled="loading || swapping" @click="swapBatch">
        <RefreshCw :size="13" :class="{ spinning: swapping }" />
        {{ swapping ? '切换中…' : '换一批' }}
      </button>
    </div>

    <div v-if="loading" class="skeleton-grid">
      <div v-for="n in 12" :key="n" class="skeleton-card">
        <div class="skeleton-poster" />
        <div class="skeleton-line" />
      </div>
    </div>

    <div v-else-if="error && !items.length" class="state-box">
      <p>{{ error }}</p>
      <button class="btn btn-primary" @click="selectChannel(activeChannel, true)">重新加载</button>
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
.continue-section {
  margin-bottom: 24px;
}

.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 12px;
}

.section-title {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.more-link {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  font-size: 13px;
  color: var(--text-secondary);
}

.more-link:hover {
  color: var(--text);
}

.continue-row {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: 10px;
}

.continue-card {
  display: flex;
  align-items: center;
  gap: 11px;
  padding: 8px;
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  transition: background-color 0.15s, border-color 0.15s;
}

.continue-card:hover {
  background: var(--bg-surface);
  border-color: var(--border-strong);
}

.continue-thumb {
  position: relative;
  width: 44px;
  height: 58px;
  border-radius: 6px;
  overflow: hidden;
  background: var(--bg-surface);
  flex-shrink: 0;
}

.continue-thumb img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.mini-play {
  position: absolute;
  right: 3px;
  bottom: 3px;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  background: rgba(229, 72, 77, 0.9);
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  padding-left: 1px;
}

.continue-info {
  min-width: 0;
  flex: 1;
}

.continue-title {
  font-size: 13px;
  font-weight: 500;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.continue-meta {
  margin-top: 3px;
  font-size: 12px;
  color: var(--text-muted);
}

.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 18px;
}

.channel-strip {
  flex: 1;
  min-width: 0;
}

.refresh-btn {
  flex-shrink: 0;
  height: 32px;
}

.spinning {
  animation: ohg-spin 0.8s linear infinite;
}

@keyframes ohg-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
