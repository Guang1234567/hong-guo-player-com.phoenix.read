<script setup lang="ts">
import { useScopeEvent } from '@/composables/useScopeEvent'

export type PanelKey = 'episodes' | 'danmaku' | 'comments'

const props = defineProps<{
  active: PanelKey
  danmakuCount: number
  commentCount: number
}>()

type PanelEvents = {
  select: [panel: PanelKey]
}

const rawEmit = defineEmits<PanelEvents>()
const ev = useScopeEvent<PanelEvents>(rawEmit)

function onSelect(panel: PanelKey) {
  ev.emit('select', panel)
}
</script>

<template>
  <div class="panel-tabs">
    <button
      class="panel-tab"
      :class="{ active: active === 'episodes' }"
      @click="onSelect('episodes')"
    >
      选集
    </button>
    <button
      class="panel-tab"
      :class="{ active: active === 'danmaku' }"
      @click="onSelect('danmaku')"
    >
      弹幕{{ danmakuCount ? ` ${danmakuCount}` : '' }}
    </button>
    <button
      class="panel-tab"
      :class="{ active: active === 'comments' }"
      @click="onSelect('comments')"
    >
      评论{{ commentCount ? ` ${commentCount}` : '' }}
    </button>
  </div>
</template>

<style scoped>
.panel-tabs {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-bottom: 12px;
}

.panel-tab {
  padding: 6px 12px;
  border-radius: 8px;
  font-size: 13px;
  color: var(--text-secondary);
  background: transparent;
  white-space: nowrap;
}

.panel-tab:hover {
  background: var(--bg-hover);
}

.panel-tab.active {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 600;
}
</style>
