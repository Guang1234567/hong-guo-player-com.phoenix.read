<script setup lang="ts">
import { ref, watch } from 'vue'
import type { Danmaku } from '@/api/client'

interface ActiveItem {
  key: string
  text: string
  track: number
  duration: number
}

const props = defineProps<{
  items: Danmaku[]
  currentTimeSec: number
  playing: boolean
  enabled: boolean
}>()

const TRACK_COUNT = 6
const active = ref<ActiveItem[]>([])
let nextIdx = 0
let lastTimeMs = -1
const trackReadyAt = new Array<number>(TRACK_COUNT).fill(0)

function resetCursor(timeMs: number) {
  active.value = []
  trackReadyAt.fill(0)
  nextIdx = props.items.findIndex((d) => d.offset_ms >= timeMs)
  if (nextIdx < 0) nextIdx = props.items.length
}

watch(
  () => props.items,
  () => {
    lastTimeMs = -1
    resetCursor(props.currentTimeSec * 1000)
  },
)

watch(
  () => props.enabled,
  (on) => {
    if (!on) {
      active.value = []
    } else {
      resetCursor(props.currentTimeSec * 1000)
    }
  },
)

watch(
  () => props.currentTimeSec,
  (sec) => {
    if (!props.enabled || !props.items.length) return
    const nowMs = sec * 1000
    if (lastTimeMs < 0 || Math.abs(nowMs - lastTimeMs) > 2500) {
      resetCursor(nowMs)
    }
    lastTimeMs = nowMs
    if (!props.playing) return

    const perfNow = performance.now()
    let spawned = 0
    while (nextIdx < props.items.length && props.items[nextIdx].offset_ms <= nowMs) {
      const dm = props.items[nextIdx]
      nextIdx++
      if (nowMs - dm.offset_ms > 1500 || spawned >= 4) continue

      let chosen = -1
      for (let t = 0; t < TRACK_COUNT; t++) {
        if (perfNow >= trackReadyAt[t]) {
          chosen = t
          break
        }
      }
      if (chosen < 0) {
        chosen = Math.floor(Math.random() * TRACK_COUNT)
      }
      const duration = Math.max(6.2, Math.min(9.5, 6 + dm.text.length * 0.12))
      trackReadyAt[chosen] = perfNow + Math.min(2600, 900 + dm.text.length * 70)
      active.value.push({
        key: `${dm.id || nextIdx}-${perfNow}-${chosen}`,
        text: dm.text,
        track: chosen,
        duration,
      })
      spawned++
    }
  },
)

function removeItem(key: string) {
  active.value = active.value.filter((item) => item.key !== key)
}
</script>

<template>
  <div v-if="enabled" class="danmaku-stage" :class="{ paused: !playing }" aria-hidden="true">
    <span
      v-for="item in active"
      :key="item.key"
      class="danmaku-item"
      :style="{
        top: `${8 + item.track * 32}px`,
        animationDuration: `${item.duration}s`,
      }"
      @animationend="removeItem(item.key)"
    >
      {{ item.text }}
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
  font-size: 15px;
  font-weight: 500;
  color: rgba(255, 255, 255, 0.9);
  text-shadow: 0 1px 3px rgba(0, 0, 0, 0.85), 0 0 1px rgba(0, 0, 0, 0.9);
  animation-name: danmaku-scroll;
  animation-timing-function: linear;
  animation-fill-mode: forwards;
  will-change: transform;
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
