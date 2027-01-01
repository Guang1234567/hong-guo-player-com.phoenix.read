<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { formatDuration, type Episode, type SeriesSummary } from '@/api/client'
import { useScopeEvent } from '@/composables/useScopeEvent'
import SideRecs from '@/components/SideRecs.vue'

const props = defineProps<{
  episodes: Episode[]
  currentEpisode: Episode | null
  autoNext: boolean
  recommends: SeriesSummary[]
}>()

type PanelEvents = {
  pick: [ep: Episode]
  'update:autoNext': [v: boolean]
}

const rawEmit = defineEmits<PanelEvents>()
const ev = useScopeEvent<PanelEvents>(rawEmit)

// 长剧分段（1-30, 31-60, ...）
const CHUNK_SIZE = 30
const activeChunk = ref(0)

const episodeChunks = computed(() => {
  const total = props.episodes.length
  const chunks: { label: string; start: number; end: number }[] = []
  for (let i = 0; i < total; i += CHUNK_SIZE) {
    const start = i
    const end = Math.min(i + CHUNK_SIZE, total)
    chunks.push({
      label: `${props.episodes[start].number}-${props.episodes[end - 1].number}`,
      start,
      end,
    })
  }
  return chunks
})

const visibleEpisodes = computed(() => {
  const ch = episodeChunks.value[activeChunk.value]
  if (!ch) return props.episodes
  return props.episodes.slice(ch.start, ch.end)
})

// 选集面板 DOM 容器：分组条与集数网格同处一个纵向滚动流，切换后把激活项滚入可视区。
const panelRef = ref<HTMLElement | null>(null)

watch(activeChunk, () => {
  void nextTick(() => {
    panelRef.value?.querySelector('.chunk-tab.active')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })
})

watch(
  () => props.currentEpisode,
  (ep) => {
    if (ep) {
      const idx = props.episodes.findIndex((x) => x.id === ep.id)
      if (idx >= 0) activeChunk.value = Math.floor(idx / CHUNK_SIZE)
    }
    void nextTick(() => {
      panelRef.value?.querySelector('.ep-btn.active')?.scrollIntoView({ block: 'nearest' })
    })
  },
)

function onPick(ep: Episode) {
  ev.emit('pick', ep)
}

function onAutoNextChange(e: Event) {
  ev.emit('update:autoNext', (e.target as HTMLInputElement).checked)
}
</script>

<template>
  <div ref="panelRef" class="episode-panel">
    <div class="ep-panel-head">
      <div class="ep-head-left">
        <h2>选集</h2>
        <span class="ep-count">
          {{ currentEpisode ? `${currentEpisode.number} / ` : '' }}{{ episodes.length }} 集
        </span>
      </div>
      <label class="toggle-label">
        <input type="checkbox" :checked="autoNext" @change="onAutoNextChange" />
        无缝连播
      </label>
    </div>

    <div v-if="episodeChunks.length > 1" class="chunk-tabs">
      <button
        v-for="(ch, idx) in episodeChunks"
        :key="ch.label"
        class="chunk-tab"
        :class="{ active: activeChunk === idx }"
        @click="activeChunk = idx"
      >
        {{ ch.label }}
      </button>
    </div>

    <div class="ep-grid">
      <button
        v-for="ep in visibleEpisodes"
        :key="ep.id"
        class="ep-btn"
        :class="{
          active: currentEpisode?.id === ep.id,
          disabled: !ep.playable,
        }"
        :disabled="!ep.playable"
        :title="ep.title || `第 ${ep.number} 集`"
        @click="onPick(ep)"
      >
        <span class="ep-num">{{ ep.number }}</span>
        <span v-if="ep.duration_seconds" class="ep-dur">{{ formatDuration(ep.duration_seconds) }}</span>
      </button>
    </div>

    <SideRecs :recommends="recommends" />
  </div>
</template>

<style scoped>
.ep-panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 12px;
}

.ep-head-left {
  display: flex;
  align-items: baseline;
  gap: 8px;
}

.ep-panel-head h2 {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.ep-count {
  font-size: 12px;
  color: var(--text-muted);
}

.toggle-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-secondary);
  cursor: pointer;
}

.chunk-tabs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-bottom: 10px;
}

.chunk-tab {
  padding: 4px 10px;
  border-radius: 6px;
  font-size: 12px;
  color: var(--text-secondary);
  background: var(--bg-surface);
  white-space: nowrap;
}

.chunk-tab.active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}

.ep-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 8px;
  padding-right: 2px;
}

@media (max-width: 1024px) {
  .ep-grid {
    grid-template-columns: repeat(auto-fill, minmax(56px, 1fr));
  }
}

.ep-btn {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 8px 4px;
  border-radius: var(--radius-sm);
  background: var(--bg-surface);
  border: 1px solid transparent;
  transition: background-color 0.15s, border-color 0.15s;
}

.ep-btn:hover:not(:disabled) {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.ep-btn.active {
  background: var(--accent);
  color: #fff;
  font-weight: 600;
}

.ep-btn.disabled {
  opacity: 0.35;
  cursor: not-allowed;
}

.ep-num {
  font-size: 14px;
  line-height: 1.2;
}

.ep-dur {
  font-size: 10px;
  opacity: 0.72;
  margin-top: 2px;
}
</style>
