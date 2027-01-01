<script setup lang="ts">
import { computed } from 'vue'
import { formatDateLabel, type Album, type Season } from '@/api/client'
import CoverImage from '@/components/CoverImage.vue'

const props = defineProps<{
  seasons: Album | null
  currentSeriesId: string
}>()

// 全系列季栏目品类：取首个带品类的季（同一部剧各季品类一致）。
const seasonsFormat = computed<string | null>(() => {
  const first = props.seasons?.seasons?.find(s => s.format)
  return first?.format || null
})

function isOnline(s: Season) {
  return !!s.episode_count
}

function isCurrent(s: Season) {
  return s.series_id === props.currentSeriesId
}
</script>

<template>
  <div v-if="seasons?.seasons?.length" class="seasons-bar">
    <div class="seasons-head">
      <span class="seasons-title">全系列季</span>
      <span v-if="seasonsFormat" class="tag season-format" :class="seasonsFormat === '漫剧' ? 'is-comic' : 'is-live'">{{ seasonsFormat }}</span>
      <span class="seasons-count">共 {{ seasons.seasons.length }} 部</span>
    </div>
    <div class="card-grid">
      <component
        :is="isOnline(s) ? 'RouterLink' : 'div'"
        v-for="s in seasons.seasons"
        :key="s.series_id"
        :to="isOnline(s) ? `/watch/${s.series_id}` : undefined"
        class="season-card"
        :class="{ active: isCurrent(s), coming: !isOnline(s) }"
      >
        <span class="season-cover">
          <CoverImage
            :src="s.cover_url"
            :alt="s.title || `第${s.index}季`"
            :fallback-text="(s.title || `第${s.index}季`).slice(0, 2)"
          />
        </span>
        <span class="season-meta">
          <span class="season-title-row">
            <span class="season-title" :title="s.title || `第${s.index}季`">{{ s.title || `第${s.index}季` }}</span>
            <span v-if="isCurrent(s)" class="tag tag-current">正在观看</span>
          </span>
          <span class="season-sub">
            <span v-if="s.episode_count">全 {{ s.episode_count }} 集</span>
            <span v-if="s.score" class="season-score">{{ s.score }}</span>
            <span v-if="s.created_at" class="season-date">{{ formatDateLabel(s.created_at) }}</span>
            <span v-if="!isOnline(s)">待上线</span>
          </span>
        </span>
      </component>
    </div>
  </div>
</template>

<style scoped>
.seasons-bar {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-top: 14px;
  padding-top: 14px;
  border-top: 1px solid var(--border);
}

.seasons-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.seasons-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--text);
}

.seasons-count {
  font-size: 12px;
  color: var(--text-muted);
}

.card-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px 12px;
}

.season-card {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border);
  background: var(--bg-surface);
  text-decoration: none;
  transition: background-color 0.15s, border-color 0.15s;
}

.season-card:not(.coming):hover {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.season-cover {
  width: 56px;
  height: 76px;
  flex: none;
  border-radius: 8px;
  overflow: hidden;
  background: var(--bg-elevated);
}

.season-meta {
  display: flex;
  flex-direction: column;
  gap: 6px;
  flex: 1;
  min-width: 0;
}

.season-title-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  min-width: 0;
}

.season-title {
  flex: 1;
  min-width: 0;
  font-size: 14.5px;
  font-weight: 600;
  color: var(--text);
  line-height: 1.35;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.season-sub {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.season-score {
  color: var(--amber);
}

.season-date {
  color: var(--text-muted);
}

.season-card.active {
  background: var(--accent-soft);
  border-color: rgba(229, 72, 77, 0.42);
}

.season-card.coming {
  cursor: not-allowed;
}

.season-card.coming .season-title {
  color: var(--text-secondary);
  font-weight: 500;
}

.season-card.coming .season-sub {
  color: var(--text-muted);
}

.tag-current {
  height: 22px;
  padding: 0 8px;
  border-radius: 11px;
  display: inline-flex;
  align-items: center;
  background: rgba(229, 72, 77, 0.12);
  color: var(--accent);
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
}

.season-format {
  height: 22px;
  padding: 0 8px;
  border-radius: 11px;
  display: inline-flex;
  align-items: center;
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
}

.season-format.is-comic {
  background: rgba(124, 92, 255, 0.12);
  color: var(--comic);
}

.season-format.is-live {
  background: rgba(48, 164, 108, 0.12);
  color: var(--success);
}
</style>
