<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { formatDateLabel, type SeriesSummary } from '@/api/client'
import CoverImage from '@/components/CoverImage.vue'

const props = defineProps<{
  adaptations: SeriesSummary[]
}>()

const router = useRouter()

interface AdaptGroup {
  key: string
  name: string
  format: string
  items: SeriesSummary[]
  cover?: string
  date?: string
  collapsible: boolean
}

interface AdaptSection {
  format: string
  label: string
  color: 'comic' | 'live'
  groups: AdaptGroup[]
}

// 剥掉标题尾部的季/部/期标与括号标注，取核心作品名（仅用于组标题展示，不归组）。
function coreAdaptName(title: string): string {
  const raw = (title || '').trim()
  let t = raw.replace(/[《》“”‘’"']/g, '')
  t = t.replace(/第[一二三四五六七八九十百0-9]+[季部期].*$/u, '')
  t = t.replace(/[一二三四五六七八九十百0-9]+[季部期]\s*$/u, '')
  t = t.trim().replace(/[-:：·—\s]+$/u, '')
  return t || raw
}

const adaptGroups = computed<AdaptGroup[]>(() => {
  const groups: AdaptGroup[] = []
  const map = new Map<string, SeriesSummary[]>()
  for (const a of props.adaptations) {
    const key = a.group_key
    const arr = map.get(key)
    if (arr) arr.push(a)
    else map.set(key, [a])
  }
  for (const [key, items] of map) {
    const first = items[0]
    groups.push({
      key,
      name: coreAdaptName(first.title),
      format: first.format || '真人短剧',
      items,
      cover: first.cover_url,
      date: first.created_at,
      collapsible: items.length > 1,
    })
  }
  // 组间顺序沿用后端：组内季/部数多的整组靠前已在后端排好，这里只做分组，不再二次排序。
  return groups
})

// 一级类型分区：保持后端返回顺序（漫剧在前、真人短剧在后），前端不重排。
const adaptSections = computed<AdaptSection[]>(() => {
  const order: string[] = []
  const map = new Map<string, AdaptGroup[]>()
  for (const g of adaptGroups.value) {
    const arr = map.get(g.format)
    if (arr) arr.push(g)
    else {
      map.set(g.format, [g])
      order.push(g.format)
    }
  }
  return order.map(format => ({
    format,
    label: format,
    color: format === '漫剧' ? 'comic' : 'live',
    groups: map.get(format) || [],
  }))
})

const collapsedAdapt = ref<Record<string, boolean>>({})

// 换剧后清空残留折叠态，避免新剧同名组沿用旧展开/收起状态。
watch(
  () => props.adaptations,
  () => {
    collapsedAdapt.value = {}
  },
)

function isAdaptCollapsed(g: AdaptGroup): boolean {
  if (!g.collapsible) return false
  return collapsedAdapt.value[g.key] !== false
}

function toggleAdapt(g: AdaptGroup): void {
  if (!g.collapsible) return
  collapsedAdapt.value[g.key] = !isAdaptCollapsed(g)
}

// 整组点击：复合组切换展开/收起；solo 组跳转到该剧。卡片自身已 @click.stop，不会冒泡重复触发。
function onAdaptGroupClick(g: AdaptGroup): void {
  if (g.collapsible) {
    toggleAdapt(g)
    return
  }
  const item = g.items[0]
  if (item && item.episode_count) {
    router.push(`/watch/${item.id}`).catch(() => {})
  }
}
</script>

<template>
  <div v-if="adaptations.length" class="seasons-bar">
    <div class="seasons-head">
      <span class="seasons-title">同原著不同版</span>
      <span class="seasons-count">共 {{ adaptations.length }} 部</span>
    </div>

    <div class="adapt-sections">
      <div v-for="sec in adaptSections" :key="sec.format" class="adapt-type">
        <div class="type-header">
          <span class="marker-col"><span class="type-dot" :class="sec.color"></span></span>
          <span class="tag season-format" :class="sec.color === 'comic' ? 'is-comic' : 'is-live'">{{ sec.label }}</span>
          <span class="type-count">{{ sec.groups.length }} 部作品</span>
        </div>
        <div class="adapt-groups">
          <div
            v-for="g in sec.groups"
            :key="g.key"
            class="adapt-group"
            :class="{ closed: isAdaptCollapsed(g) }"
            @click="onAdaptGroupClick(g)"
          >
            <div v-if="g.collapsible" class="group-row">
              <span class="marker-col"><span class="arrow" :class="g.format === '漫剧' ? 'comic' : 'live'"></span></span>
              <div class="group-label">
                <span v-if="isAdaptCollapsed(g)" class="group-cover">
                  <CoverImage :src="g.cover" :alt="g.name" :fallback-text="(g.name || '').slice(0, 2)" />
                </span>
                <span class="group-name">{{ g.name }}</span>
                <span class="sep">·</span>
                <span class="group-seasons">共 {{ g.items.length }} {{ g.items.length > 1 ? '季' : '部' }}</span>
                <span v-if="g.date" class="sep">·</span>
                <span v-if="g.date" class="group-date">{{ formatDateLabel(g.date) }}</span>
              </div>
            </div>
            <div class="group-body" :class="{ 'is-solo': !g.collapsible }">
              <span v-if="!g.collapsible" class="marker-col"><span class="group-mark" :class="g.format === '漫剧' ? 'comic' : 'live'"></span></span>
              <div class="card-grid">
                <component
                  :is="item.episode_count ? 'RouterLink' : 'div'"
                  v-for="item in g.items"
                  :key="item.id"
                  :to="item.episode_count ? `/watch/${item.id}` : undefined"
                  class="season-card"
                  :class="{ coming: !item.episode_count }"
                  @click.stop
                >
                  <span class="season-cover">
                    <CoverImage
                      :src="item.cover_url"
                      :alt="item.title"
                      :fallback-text="(item.title || '').slice(0, 2)"
                    />
                  </span>
                  <span class="season-meta">
                    <span class="season-title-row">
                      <span class="season-title" :title="item.title">{{ item.title }}</span>
                    </span>
                    <span class="season-sub">
                      <span v-if="item.episode_count">全 {{ item.episode_count }} 集</span>
                      <span v-if="item.score" class="season-score">{{ item.score }}</span>
                      <span v-if="item.created_at" class="season-date">{{ formatDateLabel(item.created_at) }}</span>
                      <span v-if="!item.episode_count">待上线</span>
                    </span>
                  </span>
                </component>
              </div>
            </div>
          </div>
        </div>
      </div>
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

/* ===== 同原著不同版：类型分区 + 分组两列网格 ===== */
.adapt-sections {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.adapt-type {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
/* 统一标记列：固定宽，标记在列内水平/垂直居中，三类标记共用同一竖线 */
.marker-col {
  width: 18px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: center;
}
.type-header {
  display: flex;
  align-items: center;
  gap: 10px;
}
.type-header .type-dot {
  width: 9px;
  height: 9px;
  border-radius: 50%;
  flex: none;
}
.type-dot.comic { background: var(--comic); }
.type-dot.live { background: var(--success); }
.type-header .type-count {
  font-size: 12px;
  color: var(--text-muted);
  white-space: nowrap;
}
.type-header::after {
  content: "";
  flex: 1;
  height: 1px;
  background: var(--border);
}

.adapt-groups {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.adapt-group {
  cursor: pointer;
  user-select: none;
}

.group-row {
  display: flex;
  align-items: center;
  gap: 10px;
}
.adapt-group .group-label {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  color: var(--text-secondary);
  padding: 4px 6px;
  border-radius: 8px;
  cursor: pointer;
  user-select: none;
  transition: background .15s;
}
.adapt-group .group-label:hover {
  background: var(--bg-hover);
}
.adapt-group .group-label .sep {
  color: var(--text-muted);
}
.adapt-group .group-label .group-name {
  color: var(--text-secondary);
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.adapt-group .group-label .group-seasons {
  color: var(--text-muted);
  white-space: nowrap;
}
.adapt-group .group-label .group-date {
  color: var(--text-muted);
  white-space: nowrap;
}

.group-cover {
  width: 56px;
  height: 76px;
  flex: none;
  border-radius: 8px;
  overflow: hidden;
  display: none;
  background: var(--bg-elevated);
}
.adapt-group.closed .group-cover {
  display: flex;
}

.adapt-group .arrow {
  width: 14px;
  height: 14px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--text-muted);
  font-size: 0;
  line-height: 1;
  flex: none;
  transition: transform .18s;
}
.adapt-group .arrow::before {
  content: "";
  width: 0;
  height: 0;
  border-left: 5px solid transparent;
  border-right: 5px solid transparent;
  border-top: 9px solid currentColor;
}
.arrow.comic { color: var(--comic); }
.arrow.live  { color: var(--success); }
.adapt-group.closed .arrow {
  transform: rotate(-90deg);
}
.adapt-group.closed .card-grid {
  display: none;
}

/* 收缩态：标题行外观与 item 卡片一致（边框/底色/圆角/内边距） */
.adapt-group.closed .group-label {
  gap: 14px;
  padding: 12px 14px;
  border: 1px solid var(--border);
  background: var(--bg-surface);
  border-radius: 12px;
}
.adapt-group.closed .group-label:hover {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.group-body {
  display: flex;
  align-items: stretch;
  gap: 10px;
}
.group-body .card-grid {
  flex: 1;
  min-width: 0;
}
.group-body.is-solo {
  align-items: center;
}
.group-body.is-solo .card-grid {
  grid-template-columns: 1fr;
}

/* 单部/单季：方块标记在组体左侧标记列内，与箭头/圆点同一竖线、垂直居中 */
.group-mark {
  width: 9px;
  height: 9px;
  border-radius: 2px;
  flex: none;
}
.group-mark.comic { background: var(--comic); }
.group-mark.live  { background: var(--success); }
</style>
