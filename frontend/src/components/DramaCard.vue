<script setup lang="ts">
import { Play } from 'lucide-vue-next'
import CoverImage from '@/components/CoverImage.vue'

defineProps<{
  id: string
  title: string
  coverUrl?: string
  episodeCount?: number
  badge?: string
  subtitle?: string
}>()
</script>

<template>
  <RouterLink :to="`/watch/${id}`" class="drama-card">
    <div class="poster-wrap">
      <CoverImage
        :src="coverUrl"
        :alt="title"
        :fallback-text="title.slice(0, 2)"
        class="poster-img"
      />

      <span v-if="badge" class="badge-top">{{ badge }}</span>
      <span v-if="episodeCount" class="badge-bottom">全{{ episodeCount }}集</span>

      <div class="hover-play" aria-hidden="true">
        <span class="play-circle">
          <Play :size="18" fill="currentColor" />
        </span>
      </div>
    </div>

    <div class="card-meta">
      <h3 class="card-title" :title="title">{{ title }}</h3>
      <p v-if="subtitle" class="card-sub">{{ subtitle }}</p>
    </div>
  </RouterLink>
</template>

<style scoped>
.drama-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.poster-wrap {
  position: relative;
  aspect-ratio: 3 / 4;
  border-radius: var(--radius-md);
  overflow: hidden;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
}

.poster-img {
  width: 100%;
  height: 100%;
  transition: transform 0.25s ease;
}

.drama-card:hover .poster-img {
  transform: scale(1.04);
}

.badge-top {
  position: absolute;
  top: 8px;
  left: 8px;
  padding: 2px 7px;
  border-radius: 4px;
  font-size: 11px;
  font-weight: 600;
  background: var(--accent);
  color: #fff;
}

.badge-bottom {
  position: absolute;
  right: 6px;
  bottom: 6px;
  padding: 2px 7px;
  border-radius: 4px;
  font-size: 11px;
  color: #f3f4f6;
  background: rgba(12, 13, 16, 0.78);
}

.hover-play {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.28);
  opacity: 0;
  transition: opacity 0.18s ease;
}

.drama-card:hover .hover-play {
  opacity: 1;
}

.play-circle {
  width: 42px;
  height: 42px;
  border-radius: 50%;
  background: rgba(229, 72, 77, 0.92);
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  padding-left: 2px;
}

.card-meta {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.card-title {
  margin: 0;
  font-size: 14px;
  font-weight: 500;
  color: var(--text);
  overflow: hidden;
  text-overflow: ellipsis;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  line-height: 1.38;
}

.drama-card:hover .card-title {
  color: #fff;
}

.card-sub {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
</style>
