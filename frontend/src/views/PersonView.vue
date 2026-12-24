<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { useRoute } from 'vue-router'
import { api, formatCount, type Person, type Work } from '@/api/client'
import DramaCard from '@/components/DramaCard.vue'
import CoverImage from '@/components/CoverImage.vue'

const route = useRoute()
const userId = computed(() => String(route.params.id || ''))

const person = ref<Person | null>(null)
const works = ref<Work[]>([])
const cursor = ref('')
const hasMore = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const error = ref('')
const sentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null
let emptyRounds = 0

async function loadPerson(id: string) {
  if (!id) return
  loading.value = true
  error.value = ''
  person.value = null
  works.value = []
  cursor.value = ''
  emptyRounds = 0
  try {
    const [p, w] = await Promise.all([api.person(id), api.personWorks(id, '')])
    person.value = p
    works.value = w.items || []
    cursor.value = w.cursor || ''
    hasMore.value = Boolean(w.has_more && w.cursor)
  } catch (e: any) {
    error.value = e?.message || '演员主页加载失败'
  } finally {
    loading.value = false
  }
}

async function loadMore() {
  loadingMore.value = true
  try {
    const w = await api.personWorks(userId.value, cursor.value)
    const seen = new Set(works.value.map((x) => x.series_id))
    const fresh = (w.items || []).filter((x) => !seen.has(x.series_id))
    works.value.push(...fresh)
    emptyRounds = fresh.length === 0 ? emptyRounds + 1 : 0
    cursor.value = w.cursor || ''
    hasMore.value = Boolean(w.has_more && w.cursor && emptyRounds < 2)
  } finally {
    loadingMore.value = false
  }
}

function maybeLoadMore() {
  if (!hasMore.value || loadingMore.value || loading.value || !works.value.length) return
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

watch(userId, (id) => loadPerson(id), { immediate: true })
</script>

<template>
  <div class="container page">
    <div v-if="loading" class="state-box">正在加载演员信息…</div>
    <div v-else-if="error" class="state-box">
      <p>{{ error }}</p>
      <button class="btn btn-primary" @click="loadPerson(userId)">重试</button>
    </div>

    <template v-else-if="person">
      <section class="profile-card">
        <div class="avatar-wrap">
          <CoverImage v-if="person.avatar_url" :src="person.avatar_url" :alt="person.name" />
        </div>
        <div class="profile-info">
          <h1 class="person-name">{{ person.name }}</h1>
          <div class="profile-tags">
            <span v-for="t in [...(person.tags || []), ...(person.labels || [])]" :key="t" class="tag">{{ t }}</span>
          </div>
          <div class="profile-stats">
            <span v-if="person.followers">粉丝 {{ formatCount(person.followers) }}</span>
            <span v-if="person.likes">获赞 {{ formatCount(person.likes) }}</span>
          </div>
          <p v-if="person.description" class="person-desc">{{ person.description }}</p>
        </div>
      </section>

      <h2 class="section-title">参演剧作</h2>
      <div v-if="!works.length" class="state-box">暂无可展示的剧作</div>
      <template v-else>
        <div class="drama-grid">
          <DramaCard
            v-for="w in works"
            :key="w.series_id"
            :id="w.series_id"
            :title="w.title"
            :cover-url="w.cover_url"
            :episode-count="w.episode_count"
            :subtitle="w.tags?.join(' · ') || (w.plays ? `${formatCount(w.plays)} 播放` : '')"
          />
        </div>
        <div ref="sentinel" class="list-sentinel" />

        <div v-if="loadingMore" class="list-footer">
          <span class="list-spinner" aria-label="加载中" />
        </div>
        <div v-else-if="!hasMore && works.length" class="list-footer list-end">
          ------- 没有更多了 -------
        </div>
      </template>
    </template>
  </div>
</template>

<style scoped>
.profile-card {
  display: flex;
  align-items: center;
  gap: 20px;
  padding: 22px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  margin-bottom: 26px;
}

@media (max-width: 600px) {
  .profile-card {
    flex-direction: column;
    text-align: center;
  }
}

.avatar-wrap {
  width: 86px;
  height: 86px;
  border-radius: 50%;
  overflow: hidden;
  background: var(--bg-surface);
  flex-shrink: 0;
}

.avatar-wrap img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.person-name {
  margin: 0;
  font-size: 22px;
  font-weight: 700;
}

.profile-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 8px;
}

.tag {
  font-size: 12px;
  padding: 2px 8px;
  border-radius: 4px;
  background: var(--bg-surface);
  color: var(--text-secondary);
}

.profile-stats {
  display: flex;
  gap: 16px;
  margin-top: 10px;
  font-size: 13px;
  color: var(--text-secondary);
}

.person-desc {
  margin: 10px 0 0;
  font-size: 13px;
  color: var(--text-muted);
}

.section-title {
  margin: 0 0 16px;
  font-size: 18px;
  font-weight: 700;
}
</style>
