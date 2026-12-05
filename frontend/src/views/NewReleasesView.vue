<script setup lang="ts">
import { ref, onMounted } from 'vue'
import { api, type NewRelease } from '@/api/client'
import DramaCard from '@/components/DramaCard.vue'

defineOptions({ name: 'NewReleasesView' })

const dates = ref<string[]>([])
const activeDate = ref('')
const items = ref<NewRelease[]>([])
const cursor = ref('')
const hasMore = ref(false)
const loading = ref(false)
const loadingMore = ref(false)
const error = ref('')

function formatDateLabel(d: string): string {
  if (d.length !== 8) return d
  const m = Number(d.slice(4, 6))
  const day = Number(d.slice(6, 8))
  return `${m}月${day}日`
}

async function loadDate(date = '', reset = true) {
  if (reset) {
    loading.value = true
    error.value = ''
    items.value = []
    cursor.value = ''
  } else {
    loadingMore.value = true
  }
  try {
    const page = await api.newReleases(reset ? date : '', reset ? '' : cursor.value)
    if (page.dates?.length) dates.value = page.dates
    activeDate.value = page.date || date
    const incoming = page.items || []
    if (reset) {
      items.value = incoming
    } else {
      const seen = new Set(items.value.map((i) => i.series_id))
      items.value.push(...incoming.filter((i) => !seen.has(i.series_id)))
    }
    cursor.value = page.cursor || ''
    hasMore.value = Boolean(page.has_more && page.cursor)
  } catch (e: any) {
    error.value = e?.message || '上新日历加载失败'
  } finally {
    loading.value = false
    loadingMore.value = false
  }
}

onMounted(() => loadDate('', true))
</script>

<template>
  <div class="container page">
    <h1 class="page-title">上新日历</h1>

    <div v-if="dates.length" class="date-strip-wrap">
      <div class="date-strip h-scroll">
        <button
          v-for="d in dates"
          :key="d"
          class="chip"
          :class="{ active: activeDate === d }"
          @click="loadDate(d, true)"
        >
          {{ formatDateLabel(d) }}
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
      <button class="btn btn-primary" @click="loadDate(activeDate, true)">重试</button>
    </div>

    <div v-else-if="!items.length" class="state-box">
      <p>当天暂无上新记录</p>
    </div>

    <template v-else>
      <div class="drama-grid">
        <DramaCard
          v-for="item in items"
          :key="item.series_id"
          :id="item.series_id"
          :title="item.title"
          :cover-url="item.cover_url"
          :episode-count="item.episode_count"
          :badge="item.online ? '已上线' : '预告'"
          :subtitle="item.heat || item.note || item.categories?.join(' · ')"
        />
      </div>

      <div v-if="hasMore" class="load-more-wrap">
        <button class="btn" :disabled="loadingMore" @click="loadDate(activeDate, false)">
          {{ loadingMore ? '正在加载…' : '加载更多' }}
        </button>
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

.date-strip-wrap {
  position: relative;
  margin-bottom: 18px;
}

.date-strip-wrap::after {
  content: '';
  position: absolute;
  top: 0;
  right: 0;
  bottom: 0;
  width: 32px;
  background: linear-gradient(90deg, transparent, var(--bg));
  pointer-events: none;
}

.date-strip {
  padding-right: 28px;
}
</style>
