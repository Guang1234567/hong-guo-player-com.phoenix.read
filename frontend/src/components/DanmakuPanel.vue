<script setup lang="ts">
import { formatDuration, type Danmaku } from '@/api/client'
import { splitSpans, type DmSpan } from '@/components/danmaku/emoji'

const props = defineProps<{
  list: Danmaku[]
  total: number
  loading: boolean
  error: string
  hasMore: boolean
  enabled: boolean
  currentSec: number
}>()

const emit = defineEmits<{
  (e: 'toggle'): void
  (e: 'seek', ms: number): void
  (e: 'reload'): void
}>()

function dmClock(ms: number): string {
  return formatDuration(ms / 1000)
}

function dmSpans(text: string): DmSpan[] {
  return splitSpans(text)
}

function isNear(d: Danmaku): boolean {
  const t = d.offset_ms / 1000
  return props.currentSec > 0 && t >= props.currentSec - 2 && t <= props.currentSec + 3
}
</script>

<template>
  <div class="dm-panel">
    <div class="dm-toolbar">
      <span class="dm-count">
        共 {{ total || list.length }} 条 · 已获取 {{ list.length }} 条
      </span>
      <button class="dm-toggle" :class="{ on: enabled }" @click="emit('toggle')">
        屏幕弹幕 {{ enabled ? '开' : '关' }}
      </button>
    </div>
    <div v-if="list.length" class="dm-list">
      <button
        v-for="(d, i) in list"
        :key="d.id || i"
        class="dm-row"
        :class="{ near: isNear(d) }"
        @click="emit('seek', d.offset_ms)"
      >
        <span class="dm-time">{{ dmClock(d.offset_ms) }}</span>
        <span class="dm-text">
          <template v-for="(span, si) in dmSpans(d.text)" :key="si">
            <span v-if="span.kind === 'emoji'" class="dm-emoji">{{ span.value }}</span>
            <template v-else>{{ span.value }}</template>
          </template>
        </span>
        <span v-if="d.likes && d.likes > 0" class="dm-likes">♡ {{ d.likes }}</span>
      </button>
    </div>
    <div v-else class="dm-empty">
      <template v-if="loading">正在加载弹幕…</template>
      <template v-else-if="error">
        <span>{{ error }}</span>
        <button class="dm-retry" @click="emit('reload')">重试</button>
      </template>
      <template v-else-if="hasMore || total > 0">
        <span>暂未获取到可显示的弹幕</span>
        <span v-if="!hasMore && total > 0" class="dm-empty-sub">红果只向每台设备下发部分精选弹幕，本集没有下发到这台设备的弹幕</span>
        <button class="dm-retry" @click="emit('reload')">{{ hasMore ? '加载更多弹幕' : '重新加载' }}</button>
      </template>
      <template v-else>本集暂无弹幕</template>
    </div>
  </div>
</template>

<style scoped>
.dm-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-height: 0;
}

.dm-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  color: var(--text-muted);
}

.dm-toggle {
  flex: none;
  padding: 4px 10px;
  border-radius: 6px;
  font-size: 12px;
  color: var(--text-secondary);
  background: var(--bg-surface);
  border: 1px solid var(--border-strong);
  white-space: nowrap;
}

.dm-toggle.on {
  background: var(--accent-soft);
  color: var(--accent);
  border-color: transparent;
  font-weight: 600;
}

.dm-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-right: 2px;
}

.dm-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--bg-surface);
  border: 1px solid transparent;
  text-align: left;
  transition: background-color 0.15s, border-color 0.15s;
}

.dm-row:hover {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.dm-row.near {
  background: var(--accent-soft);
}

.dm-row.near .dm-text {
  color: var(--accent);
}

.dm-time {
  flex: none;
  width: 42px;
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  color: var(--text-muted);
}

.dm-text {
  flex: 1;
  min-width: 0;
  font-size: 13px;
  line-height: 1.45;
  color: var(--text);
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.dm-emoji {
  font-size: 1.3em;
  vertical-align: -0.15em;
}

.dm-likes {
  flex: none;
  font-size: 12px;
  color: var(--text-muted);
}

.dm-empty {
  padding: 32px 0;
  text-align: center;
  font-size: 13px;
  color: var(--text-muted);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
}

.dm-empty-sub {
  max-width: 240px;
  font-size: 11.5px;
  line-height: 1.6;
}

.dm-retry {
  padding: 5px 14px;
  border-radius: 8px;
  border: 1px solid var(--accent);
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}
</style>
