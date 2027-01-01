<script setup lang="ts">
import { SkipBack, SkipForward, Download, RefreshCw, MessageSquareText } from 'lucide-vue-next'
import type { PlaybackMode } from '@/stores/prefs'
import { useScopeEvent } from '@/composables/useScopeEvent'

export interface QualityOption {
  token: string
  label: string
  playable: boolean
}

export interface RouteOption {
  value: PlaybackMode
  label: string
}

export type DownloadKind = 'vmp4' | 'link' | 'disabled' | 'none'

export interface DownloadState {
  kind: DownloadKind
  href: string
  downloading: boolean
  title: string
}

const props = defineProps<{
  hasPrev: boolean
  hasNext: boolean
  danmakuEnabled: boolean
  danmakuCount: number
  qualityOptions: QualityOption[]
  selectedToken: string
  playbackRate: number
  downloadState: DownloadState
  canRetry: boolean
  showRoute: boolean
  activeRoute: PlaybackMode
  routeOptions: RouteOption[]
}>()

type CtrlEvents = {
  prev: []
  next: []
  'toggle-danmaku': []
  'select-quality': [token: string]
  'update:playbackRate': [v: number]
  download: []
  retry: []
  'select-route': [route: PlaybackMode]
}

const rawEmit = defineEmits<CtrlEvents>()
const ev = useScopeEvent<CtrlEvents>(rawEmit)
</script>

<template>
  <div class="control-bar">
    <div class="ctrl-group">
      <button class="btn btn-sm ctrl-btn" :disabled="!hasPrev" @click="ev.emit('prev')">
        <SkipBack :size="14" />
        上一集
      </button>
      <button class="btn btn-sm btn-primary ctrl-btn" :disabled="!hasNext" @click="ev.emit('next')">
        下一集
        <SkipForward :size="14" />
      </button>
      <button
        class="btn btn-sm ctrl-btn"
        :class="{ 'btn-active': danmakuEnabled }"
        @click="ev.emit('toggle-danmaku')"
      >
        <MessageSquareText :size="14" />
        弹幕{{ danmakuEnabled ? '开' : '关' }}
        <span v-if="danmakuCount" class="mini-count">({{ danmakuCount }})</span>
      </button>
    </div>

    <div class="ctrl-group">
      <select
        v-if="qualityOptions.length"
        class="ctrl-select quality-select"
        aria-label="清晰度"
        :value="selectedToken"
        @change="ev.emit('select-quality', ($event.target as HTMLSelectElement).value)"
      >
        <option v-for="q in qualityOptions" :key="q.token" :value="q.token" :disabled="!q.playable">
          {{ q.label }}
        </option>
      </select>

      <select
        class="ctrl-select"
        aria-label="播放倍速"
        :value="playbackRate"
        @change="ev.emit('update:playbackRate', Number(($event.target as HTMLSelectElement).value))"
      >
        <option :value="0.75">0.75x</option>
        <option :value="1">1.0x</option>
        <option :value="1.25">1.25x</option>
        <option :value="1.5">1.5x</option>
        <option :value="2">2.0x</option>
      </select>

      <button
        v-if="downloadState.kind === 'vmp4'"
        class="btn btn-sm ctrl-btn"
        :disabled="downloadState.downloading"
        :title="downloadState.title"
        @click="ev.emit('download')"
      >
        <Download :size="14" />
        {{ downloadState.downloading ? '下载中…' : '下载' }}
      </button>
      <a
        v-else-if="downloadState.kind === 'link'"
        :href="downloadState.href"
        class="btn btn-sm ctrl-btn"
        :title="downloadState.title"
      >
        <Download :size="14" />
        下载
      </a>
      <button
        v-else-if="downloadState.kind === 'disabled'"
        disabled
        class="btn btn-sm ctrl-btn"
        :title="downloadState.title"
      >
        <Download :size="14" />
        下载（需安装 ffmpeg）
      </button>

      <button
        v-if="canRetry"
        class="btn btn-sm ctrl-btn ctrl-icon-btn"
        title="重新解析播放地址"
        aria-label="重新解析播放地址"
        @click="ev.emit('retry')"
      >
        <RefreshCw :size="14" />
      </button>
    </div>

    <div v-if="showRoute" class="ctrl-group ctrl-row-end">
      <select
        class="ctrl-select"
        aria-label="解码路线"
        :value="activeRoute"
        title="vff：ffmpeg 库内解密重封装直喂；vmp4：纯 Go 按需解密直喂；MSE 单 SB：单 SourceBuffer 混装；MSE 双 SB：视/音双 SourceBuffer 分轨；全局轴：分片 tfdt 自带整集绝对位置，前端 offset 置 0"
        @change="ev.emit('select-route', ($event.target as HTMLSelectElement).value as PlaybackMode)"
      >
        <option v-for="r in routeOptions" :key="r.value" :value="r.value">{{ r.label }}</option>
      </select>
    </div>
  </div>
</template>

<style scoped>
.control-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 10px 14px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
}

.ctrl-group {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.ctrl-row-end {
  width: 100%;
  justify-content: flex-end;
}

.btn-active {
  border-color: var(--accent);
  color: #fff;
  background: var(--accent-soft);
}

.mini-count {
  font-size: 11px;
  opacity: 0.8;
}

.ctrl-btn {
  height: 32px;
  padding: 0 11px;
}

.ctrl-icon-btn {
  width: 32px;
  padding: 0;
}

.ctrl-select {
  height: 32px;
  padding: 0 8px;
  border-radius: var(--radius-sm);
  border: 1px solid var(--border);
  background: var(--bg-surface);
  color: var(--text);
  font-size: 13px;
  outline: none;
  white-space: nowrap;
}

@media (max-width: 640px) {
  .control-bar {
    padding: 10px;
    gap: 8px;
  }
  .ctrl-group {
    width: 100%;
    gap: 6px;
  }
  .ctrl-select {
    flex: 1;
    min-width: 0;
  }
  .quality-select {
    flex: 1.6;
  }
}
</style>
