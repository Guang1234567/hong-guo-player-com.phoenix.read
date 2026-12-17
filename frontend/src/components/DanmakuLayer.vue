<script setup lang="ts">
import { ref, watch, reactive } from 'vue'
import type { Danmaku } from '@/api/client'
import {
  DanmakuEngine,
  TOP_OFFSET,
  LANE_HEIGHT,
  DM_GAP,
  badgeClass as dmBadgeClass,
  type ActiveItem,
} from './danmaku/engine'

const props = defineProps<{
  items: Danmaku[]
  currentTimeSec: number
  playing: boolean
  enabled: boolean
}>()

const stageEl = ref<HTMLElement | null>(null)
const engine = reactive(new DanmakuEngine())

function screenWidth(): number {
  return stageEl.value?.clientWidth || window.innerWidth || 1280
}

function onEnter(item: ActiveItem) {
  engine.hoverKey = item.key
  engine.markHoldStart(item)
}

function rectOf(key: string): DOMRect | null {
  const el = stageEl.value?.querySelector(`[data-key="${key}"]`)
  return el ? el.getBoundingClientRect() : null
}

/** 瞬时矩形水平冲突：两条水平区间仍交叠且间距不足 gap（同轨垂直由引擎过滤）。 */
function rectConflict(me: ActiveItem, other: ActiveItem): boolean {
  const rm = rectOf(me.key)
  const ro = rectOf(other.key)
  if (!rm || !ro) return false
  return rm.left < ro.right - DM_GAP && ro.left < rm.right - DM_GAP
}

function onLeave(item: ActiveItem) {
  engine.releaseHover(item, rectConflict)
  engine.hoverKey = null
}

function removeItem(key: string) {
  engine.remove(key)
}

watch(
  () => props.items,
  () => {
    engine.resetCursor(props.currentTimeSec * 1000, props.items)
  },
)

watch(
  () => props.enabled,
  (on) => {
    if (!on) {
      engine.active.splice(0, engine.active.length)
    } else {
      engine.resetCursor(props.currentTimeSec * 1000, props.items)
    }
  },
)

watch(
  () => props.currentTimeSec,
  (sec) => {
    if (!props.enabled || !props.items.length) return
    engine.feed({
      items: props.items,
      nowMs: sec * 1000,
      playing: props.playing,
      screenW: screenWidth(),
      perfNow: performance.now(),
    })
  },
)
</script>

<template>
  <div v-if="enabled" ref="stageEl" class="danmaku-stage" :class="{ paused: !playing }" aria-hidden="true">
    <span
      v-for="item in engine.active"
      :key="item.key"
      class="danmaku-item"
      :data-key="item.key"
      :class="{
        hovered: engine.hoverKey === item.key,
        'no-hover': engine.hoverKey !== null && engine.hoverKey !== item.key,
      }"
      :style="{
        top: `${TOP_OFFSET + item.track * LANE_HEIGHT}px`,
        animationDuration: `${item.duration}s`,
      }"
      @animationend="removeItem(item.key)"
      @mouseenter="onEnter(item)"
      @mouseleave="onLeave(item)"
    >
      <template v-for="(span, i) in item.spans" :key="i">
        <span v-if="span.kind === 'emoji'" class="dm-emoji">{{ span.value }}</span>
        <template v-else>{{ span.value }}</template>
      </template>
      <span v-if="item.count >= 2" class="dm-badge" :class="dmBadgeClass(item.count)">
        <span class="dm-badge-x">×</span><span class="dm-badge-n">{{ item.count }}</span>
      </span>
    </span>
  </div>
</template>

<style scoped>
.danmaku-stage {
  position: absolute;
  inset: 0;
  overflow: hidden;
  pointer-events: none;
  z-index: 5;
  container-type: inline-size;
}

.danmaku-item {
  position: absolute;
  left: 100%;
  white-space: nowrap;
  font-size: 18px;
  font-weight: 700;
  line-height: 1.2;
  color: #fff;
  pointer-events: auto;
  cursor: pointer;
  /* 细描边：8 方向 0.5px 黑边 + 轻投影（描边与阴影厚度/不透明度减半） */
  text-shadow:
    0 0.5px 1px rgba(0, 0, 0, 0.43),
    -0.5px 0 0.5px rgba(0, 0, 0, 0.45),
    0.5px 0 0.5px rgba(0, 0, 0, 0.45),
    0 -0.5px 0.5px rgba(0, 0, 0, 0.45),
    0 0.5px 0.5px rgba(0, 0, 0, 0.45),
    -0.5px -0.5px 0.5px rgba(0, 0, 0, 0.45),
    0.5px -0.5px 0.5px rgba(0, 0, 0, 0.45),
    -0.5px 0.5px 0.5px rgba(0, 0, 0, 0.45),
    0.5px 0.5px 0.5px rgba(0, 0, 0, 0.45);
  animation-name: danmaku-scroll;
  animation-timing-function: linear;
  animation-fill-mode: forwards;
  will-change: transform;
}

/* 悬停：置顶到最前，深色半透明圆角底衬 + 淡色轮廓，自身暂停滚动，移出恢复 */
.danmaku-item.hovered {
  z-index: 10;
  animation-play-state: paused;
  background: rgba(0, 0, 0, 0.55);
  outline: 1px solid rgba(255, 255, 255, 0.25);
  border-radius: 8px;
  padding: 1px 8px;
}

/* 悬停期间其余弹幕不接收指针事件，飘过也不抢高亮 */
.danmaku-item.no-hover {
  pointer-events: none;
}

.dm-emoji {
  font-size: 1.3em;
  vertical-align: -0.15em;
  text-shadow: none;
  filter: drop-shadow(0 0.5px 0.5px rgba(0, 0, 0, 0.3));
}

.dm-badge {
  display: inline-flex;
  align-items: baseline;
  gap: 1px;
  margin-left: 5px;
  padding: 1px 7px;
  border-radius: 999px;
  line-height: 1;
  vertical-align: baseline;
  border: 1px solid rgba(255, 255, 255, 0.28);
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.5);
}

/* 参照端：× 号 0.62em/800，数字 0.84em/900，均斜体 */
.dm-badge-x {
  font-size: 0.62em;
  font-weight: 800;
  font-style: italic;
}

.dm-badge-n {
  font-size: 0.84em;
  font-weight: 900;
  font-style: italic;
}

.dm-badge-cool {
  background: linear-gradient(180deg, #ffe58a, #ffc23d);
  color: #fff;
}

.dm-badge-warm {
  background: linear-gradient(180deg, #ffb547, #ff7a1a);
  color: #fff;
}

.dm-badge-hot {
  background: linear-gradient(180deg, #ff6b8b, #fe2c55);
  color: #fff;
}

.danmaku-stage.paused .danmaku-item {
  animation-play-state: paused;
}

@keyframes danmaku-scroll {
  from {
    transform: translateX(0);
  }
  to {
    transform: translateX(calc(-100% - 100cqw));
  }
}
</style>
