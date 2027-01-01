<script setup lang="ts">
import { computed } from 'vue'
import { formatCount, type Series } from '@/api/client'
import { libraryStore } from '@/stores/history'
import { Bookmark, BookmarkCheck, Flame, Eye, Lock } from 'lucide-vue-next'

const props = defineProps<{
  series: Series | null
  episodeNumber: number | null
  episodeCount: number
  isProtected: boolean
  drmLabel: string
}>()

const isFav = computed(() => (props.series ? libraryStore.isFavorite(props.series.id) : false))

function toggleFavorite() {
  if (!props.series) return
  libraryStore.toggleFavorite({
    seriesId: props.series.id,
    title: props.series.title,
    coverUrl: props.series.cover_url,
    episodeCount: props.series.episode_count || props.episodeCount,
  })
}
</script>

<template>
  <div class="info-header">
    <div class="info-top">
      <div>
        <h1 class="series-title">
          {{ series?.title }}
          <span v-if="episodeNumber" class="ep-now">第 {{ episodeNumber }} 集</span>
        </h1>
        <div class="meta-line">
          <span v-if="series?.right_text">{{ series.right_text }}</span>
          <span v-else-if="episodeCount">共 {{ episodeCount }} 集</span>
          <span v-if="series?.heat" class="meta-icon">
            <Flame :size="13" />
            {{ formatCount(series.heat) }} 热度
          </span>
          <span v-if="series?.play_count" class="meta-icon">
            <Eye :size="13" />
            {{ formatCount(series.play_count) }} 播放
          </span>
          <span v-if="isProtected" class="meta-icon drm-note">
            <Lock :size="12" />
            {{ drmLabel }}
          </span>
        </div>
      </div>

      <button class="btn" :class="{ 'btn-primary': isFav }" @click="toggleFavorite">
        <BookmarkCheck v-if="isFav" :size="16" />
        <Bookmark v-else :size="16" />
        {{ isFav ? '已追剧' : '加入片单' }}
      </button>
    </div>

    <div v-if="series?.rows?.length" class="tags-row">
      <span v-for="(r, idx) in series.rows" :key="idx" class="info-tag">{{ r.text }}</span>
    </div>

    <p v-if="series?.description" class="series-desc">{{ series.description }}</p>
  </div>
</template>

<style scoped>
.info-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 14px;
  flex-wrap: wrap;
}

.series-title {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
  line-height: 1.35;
}

.ep-now {
  font-size: 14px;
  font-weight: 500;
  color: var(--accent);
  margin-left: 8px;
}

.meta-line {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 14px;
  margin-top: 8px;
  font-size: 13px;
  color: var(--text-secondary);
}

.meta-icon {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.drm-note {
  color: var(--success);
}

.tags-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 12px;
}

.info-tag {
  font-size: 12px;
  color: var(--text-secondary);
  background: var(--bg-surface);
  padding: 3px 9px;
  border-radius: 5px;
}

.series-desc {
  margin: 14px 0 0;
  font-size: 14px;
  color: var(--text-secondary);
  line-height: 1.65;
}
</style>
