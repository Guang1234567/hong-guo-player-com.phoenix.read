<script setup lang="ts">
import type { SeriesSummary } from '@/api/client'
import CoverImage from '@/components/CoverImage.vue'

defineProps<{
  recommends: SeriesSummary[]
}>()
</script>

<template>
  <section v-if="recommends.length" class="side-recs">
    <h3 class="side-recs-title">同类型漫剧推荐</h3>
    <RouterLink
      v-for="item in recommends"
      :key="item.id"
      :to="`/watch/${item.id}`"
      class="side-rec-row"
    >
      <span class="side-rec-cover">
        <CoverImage
          :src="item.cover_url"
          :alt="item.title"
          :fallback-text="item.title.slice(0, 2)"
        />
      </span>
      <span class="side-rec-meta">
        <span class="side-rec-title" :title="item.title">{{ item.title }}</span>
        <span class="side-rec-sub">
          <span v-if="item.episode_count">全{{ item.episode_count }}集</span>
          <span v-if="item.score" class="side-rec-score">{{ item.score }}</span>
        </span>
      </span>
    </RouterLink>
  </section>
</template>

<style scoped>
.side-recs {
  margin-top: 16px;
  padding-top: 16px;
  border-top: 1px solid var(--border);
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.side-recs-title {
  margin: 0 0 2px;
  font-size: 14px;
  font-weight: 700;
}

.side-rec-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-strong);
  transition: background-color 0.15s, border-color 0.15s;
}

.side-rec-row:hover {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.side-rec-cover {
  width: 44px;
  height: 58px;
  flex: none;
  border-radius: 6px;
  overflow: hidden;
  background: var(--bg-elevated);
}

.side-rec-meta {
  display: flex;
  flex-direction: column;
  gap: 5px;
  min-width: 0;
  flex: 1;
}

.side-rec-title {
  flex: 1;
  min-width: 0;
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
  line-height: 1.35;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.side-rec-sub {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-muted);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.side-rec-score {
  color: var(--amber);
}
</style>
