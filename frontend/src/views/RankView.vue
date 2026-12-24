<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { api, type ShortRanking, type RankItem } from '@/api/client'
import CoverImage from '@/components/CoverImage.vue'
import { TrendingUp, TrendingDown, Minus, Flame } from 'lucide-vue-next'

defineOptions({ name: 'RankView' })

const ranking = ref<ShortRanking | null>(null)
const items = ref<RankItem[]>([])
const activeContent = ref('')
const activeBoard = ref('')
const cursor = ref('')
const hasMore = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const error = ref('')
const sentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null

const currentBoards = computed(() => {
  const c = ranking.value?.contents?.find((x) => x.id === activeContent.value)
  return c?.boards || []
})

async function loadRank(content = activeContent.value, board = activeBoard.value, reset = true) {
  if (reset) {
    loading.value = true
    error.value = ''
    items.value = []
    cursor.value = ''
  } else {
    loadingMore.value = true
  }
  try {
    const res = await api.shortRank(content, board, reset ? '' : cursor.value)
    ranking.value = res
    activeContent.value = res.content
    activeBoard.value = res.board
    if (reset) {
      items.value = res.items || []
    } else {
      items.value.push(...(res.items || []))
    }
    cursor.value = res.cursor || ''
    hasMore.value = Boolean(res.has_more && res.cursor)
  } catch (e: any) {
    error.value = e?.message || '榜单加载失败'
  } finally {
    loading.value = false
    loadingMore.value = false
  }
}

function selectContent(id: string) {
  loadRank(id, '', true)
}

function selectBoard(id: string) {
  loadRank(activeContent.value, id, true)
}

function itemLink(item: RankItem): string {
  if (item.user_id && !item.series_id) {
    return `/person/${item.user_id}`
  }
  return item.series_id ? `/watch/${item.series_id}` : '/'
}

function maybeLoadMore() {
  if (!hasMore.value || loadingMore.value || loading.value || !items.value.length) return
  loadRank(activeContent.value, activeBoard.value, false)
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

onMounted(() => loadRank('', '', true))
</script>

<template>
  <div class="container page">
    <div class="page-head">
      <h1 class="page-title">短剧排行榜</h1>
      <span v-if="ranking?.version" class="version-tag">{{ ranking.version }}</span>
    </div>

    <div v-if="ranking?.contents?.length" class="tabs-stack">
      <div class="h-scroll">
        <button
          v-for="c in ranking.contents"
          :key="c.id"
          class="chip"
          :class="{ active: activeContent === c.id }"
          @click="selectContent(c.id)"
        >
          {{ c.name }}
        </button>
      </div>

      <div v-if="currentBoards.length > 1" class="sub-tabs h-scroll">
        <button
          v-for="b in currentBoards"
          :key="b.id"
          class="sub-tab"
          :class="{ active: activeBoard === b.id }"
          @click="selectBoard(b.id)"
        >
          {{ b.name }}
        </button>
      </div>
    </div>

    <div v-if="loading" class="rank-skeleton">
      <div v-for="n in 8" :key="n" class="rank-skel-row" />
    </div>

    <div v-else-if="error && !items.length" class="state-box">
      <p>{{ error }}</p>
      <button class="btn btn-primary" @click="loadRank(activeContent, activeBoard, true)">重试</button>
    </div>

    <template v-else>
      <div class="rank-list">
        <RouterLink v-for="(item, idx) in items" :key="`${item.series_id || item.user_id || idx}-${idx}`" :to="itemLink(item)" class="rank-row">
          <div class="rank-num" :class="{ top1: (item.position || idx + 1) === 1, top2: (item.position || idx + 1) === 2, top3: (item.position || idx + 1) === 3 }">
            {{ item.promoted ? '荐' : item.position || item.rank || idx + 1 }}
          </div>

          <div class="rank-cover" :class="{ avatar: !item.series_id && !!item.avatar_url }">
            <CoverImage
              v-if="item.cover_url || item.avatar_url"
              :src="item.cover_url || item.avatar_url"
              :alt="item.title || item.actor"
            />
          </div>

          <div class="rank-info">
            <div class="rank-title-row">
              <span class="rank-title">{{ item.title || item.actor }}</span>
              <span v-if="item.promoted" class="promo-tag">平台推荐</span>
              <span v-else-if="item.change" class="change-tag" :class="`chg-${item.change.kind}`">
                <TrendingUp v-if="item.change.kind === 1" :size="13" />
                <TrendingDown v-else-if="item.change.kind === 2" :size="13" />
                <Minus v-else-if="item.change.kind === 3" :size="13" />
                <template v-if="item.change.kind === 0">新上榜</template>
                <template v-else-if="item.change.places">{{ item.change.places }}</template>
              </span>
            </div>

            <div class="rank-meta">
              <span v-if="item.episode_count">全 {{ item.episode_count }} 集</span>
              <span v-if="item.actor && item.title">{{ item.actor }}</span>
              <span v-for="d in item.details || []" :key="d">{{ d }}</span>
            </div>
            <p v-if="item.intro" class="rank-intro">{{ item.intro }}</p>
          </div>

          <div v-if="item.score" class="rank-score">
            <Flame :size="14" />
            <span>{{ item.score }}</span>
          </div>
        </RouterLink>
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
.page-head {
  display: flex;
  align-items: baseline;
  gap: 12px;
  margin-bottom: 16px;
}

.page-title {
  margin: 0;
  font-size: 22px;
  font-weight: 700;
}

.version-tag {
  font-size: 12px;
  color: var(--text-muted);
}

.tabs-stack {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 20px;
}

.sub-tabs {
  display: flex;
  gap: 16px;
  border-bottom: 1px solid var(--border);
  overflow-x: auto;
}

.sub-tab {
  padding: 8px 2px 10px;
  font-size: 14px;
  color: var(--text-secondary);
  border-bottom: 2px solid transparent;
  white-space: nowrap;
}

.sub-tab:hover {
  color: var(--text);
}

.sub-tab.active {
  color: var(--text);
  font-weight: 600;
  border-bottom-color: var(--accent);
}

.rank-list {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

@media (max-width: 860px) {
  .rank-list {
    grid-template-columns: 1fr;
  }
}

.rank-row {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px 14px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  min-width: 0;
  width: 100%;
  overflow: hidden;
  transition: background-color 0.15s, border-color 0.15s;
}

.rank-row:hover {
  background: var(--bg-surface);
  border-color: var(--border-strong);
}

.rank-num {
  width: 24px;
  text-align: center;
  font-size: 16px;
  font-weight: 700;
  color: var(--text-muted);
  flex-shrink: 0;
}

.rank-num.top1 {
  color: #f5a524;
}

.rank-num.top2 {
  color: #c7cedb;
}

.rank-num.top3 {
  color: #d08852;
}

.rank-cover {
  width: 54px;
  height: 72px;
  border-radius: 6px;
  overflow: hidden;
  background: var(--bg-surface);
  flex-shrink: 0;
}

.rank-cover.avatar {
  width: 56px;
  height: 56px;
  border-radius: 50%;
}

.rank-cover img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.rank-info {
  flex: 1;
  min-width: 0;
  overflow: hidden;
}

.rank-title-row {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.rank-title {
  flex: 0 1 auto;
  min-width: 0;
  font-size: 15px;
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.promo-tag {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--bg-hover);
  color: var(--text-secondary);
  flex-shrink: 0;
}

.change-tag {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  font-size: 11px;
  flex-shrink: 0;
}

.chg-0 {
  color: var(--amber);
}
.chg-1 {
  color: var(--accent);
}
.chg-2 {
  color: var(--success);
}
.chg-3 {
  color: var(--text-muted);
}

.rank-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 5px;
  font-size: 12px;
  color: var(--text-secondary);
}

.rank-intro {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.rank-score {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 12px;
  color: var(--accent);
  flex-shrink: 0;
  white-space: nowrap;
}

@media (max-width: 520px) {
  .rank-row {
    padding: 10px;
    gap: 10px;
  }
  .rank-cover {
    width: 48px;
    height: 64px;
  }
  .rank-title {
    font-size: 14px;
  }
  .rank-score {
    font-size: 11px;
  }
}

.rank-skeleton {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.rank-skel-row {
  height: 98px;
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
}

@media (max-width: 860px) {
  .rank-skeleton {
    grid-template-columns: 1fr;
  }
}
</style>
