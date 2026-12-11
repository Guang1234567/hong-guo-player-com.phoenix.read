<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import type { Episode, StreamOption, Danmaku } from '@/api/client'
import { formatDuration, toMediaUrl } from '@/api/client'
import { prefsStore } from '@/stores/prefs'
import { runtimeStore } from '@/stores/runtime'
import { createPlayer } from '@/media/playerFactory'
import type { BasePlayerSession, PlayerMode, PlaybackSnapshot } from '@/media/playerSession'
import DanmakuLayer from '@/components/DanmakuLayer.vue'
import {
  Play,
  Pause,
  SkipBack,
  SkipForward,
  Maximize,
  Minimize,
  Monitor,
  PictureInPicture2,
  Volume2,
  VolumeX,
  MessageSquareText,
  ListVideo,
  Loader2,
  RefreshCw,
  X,
} from 'lucide-vue-next'

const props = defineProps<{
  seriesTitle: string
  episodes: Episode[]
  currentEpisode: Episode | null
  activeStream: StreamOption | null
  streams: StreamOption[]
  selectedToken: string
  nextEpisode: Episode | null
  nextStream: StreamOption | null
  danmakuList: Danmaku[]
  danmakuEnabled: boolean
  autoNext: boolean
  playbackRate: number
  isVertical: boolean
  playLoading: boolean
  playError: string
  resumeSeconds: number
  durationHint?: number
}>()

const emit = defineEmits<{
  (e: 'prev'): void
  (e: 'next', seamlessReady: boolean): void
  (e: 'select-episode', ep: Episode): void
  (e: 'switch-quality', token: string): void
  (e: 'update:danmakuEnabled', val: boolean): void
  (e: 'update:autoNext', val: boolean): void
  (e: 'update:playbackRate', val: number): void
  (e: 'retry'): void
  (e: 'time-update', sec: number, duration: number): void
  (e: 'request-preload-next'): void
  (e: 'mode-change', mode: 'direct' | 'proxy'): void
}>()

const stageRef = ref<HTMLElement | null>(null)
const progressBarRef = ref<HTMLElement | null>(null)
const videoRefs = ref<(HTMLVideoElement | null)[]>([null, null])

// Dual-video ping-pong slots for seamless handover
const activeSlot = ref<0 | 1>(0)
const slotSrc = ref<[string, string]>(['', ''])
const slotToken = ref<[string, string]>(['', ''])
const slotPlayer: [BasePlayerSession | null, BasePlayerSession | null] = [null, null]
const slotMode: [PlayerMode | null, PlayerMode | null] = [null, null]
const slotLoadGen: [number, number] = [0, 0]
const preloadReady = ref(false)
const preloadRequestedFor = ref('')

// Playback UI state
const isPlaying = ref(false)
const isBuffering = ref(false)
const streamError = ref('')
const currentTime = ref(0)
const duration = ref(0)
const bufferedEnd = ref(0)
// Server-side fast-seek offset when streaming uncached fMP4 with ?start=<sec>
const streamOffsetSec = ref(0)

// Progress bar scrubbing & hover preview
const isScrubbing = ref(false)
const scrubTime = ref(0)
const hoverTime = ref<number | null>(null)
const hoverPct = ref(0)

// Fullscreen (native container fullscreen + CSS web-fullscreen)
const isNativeFullscreen = ref(false)
const isPseudoFullscreen = ref(false)
const isFullscreen = computed(() => isNativeFullscreen.value || isPseudoFullscreen.value)
const pipSupported = typeof document !== 'undefined' && 'pictureInPictureEnabled' in document

// HUD visibility, fullscreen drawer & transient OSD toast
const hudVisible = ref(true)
const drawerOpen = ref(false)
const toastText = ref('')
const holdSpeedActive = ref(false)

let hudTimer: ReturnType<typeof setTimeout> | null = null
let toastTimer: ReturnType<typeof setTimeout> | null = null
let clickTimer: ReturnType<typeof setTimeout> | null = null
let holdRightTimer: ReturnType<typeof setTimeout> | null = null
let wheelResetTimer: ReturnType<typeof setTimeout> | null = null
let bufferingWatchdog: ReturnType<typeof setTimeout> | null = null
let wheelAccum = 0
let wheelCooldownUntil = 0
let pendingResumeSec = 0
let lastTouchTapAt = 0
let touchStartY = 0
let touchStartX = 0
let touchMoved = false
// 缓冲饥饿看门狗：进入播放后若长时间回不到 playing，自动降级，避免永久转圈
const BUFFER_WATCHDOG_MS = 9000
let recovering = false
let hasPlayedOnce = false

const hasPrev = computed(() => {
  if (!props.currentEpisode) return false
  const idx = props.episodes.findIndex((e) => e.id === props.currentEpisode!.id)
  return idx > 0
})

const hasNext = computed(() => {
  if (!props.currentEpisode) return false
  const idx = props.episodes.findIndex((e) => e.id === props.currentEpisode!.id)
  return idx >= 0 && idx < props.episodes.length - 1
})

const displayTime = computed(() => (isScrubbing.value ? scrubTime.value : currentTime.value))

const progressPct = computed(() => {
  if (!duration.value || duration.value <= 0) return 0
  return Math.min(100, Math.max(0, (displayTime.value / duration.value) * 100))
})

const bufferedPct = computed(() => {
  if (!duration.value || duration.value <= 0) return 0
  return Math.min(100, Math.max(0, (bufferedEnd.value / duration.value) * 100))
})

const inactiveSlot = computed<0 | 1>(() => (activeSlot.value === 0 ? 1 : 0))

function activeVideo(): HTMLVideoElement | null {
  return videoRefs.value[activeSlot.value] || null
}

function setVideoRef(idx: 0 | 1, el: any) {
  videoRefs.value[idx] = el as HTMLVideoElement | null
}

function showToast(text: string, ms = 1100) {
  toastText.value = text
  if (toastTimer) clearTimeout(toastTimer)
  toastTimer = setTimeout(() => {
    toastText.value = ''
  }, ms)
}

function showHud(autoHide = true) {
  hudVisible.value = true
  if (hudTimer) clearTimeout(hudTimer)
  if (autoHide && isPlaying.value && !drawerOpen.value && !isScrubbing.value) {
    hudTimer = setTimeout(() => {
      if (isPlaying.value && !drawerOpen.value && !isScrubbing.value) {
        hudVisible.value = false
      }
    }, 3000)
  }
}

function applyAudioPrefs(el: HTMLVideoElement | null) {
  if (!el) return
  el.volume = prefsStore.volume
  el.muted = prefsStore.muted
  el.playbackRate = holdSpeedActive.value ? 2 : props.playbackRate
}

/** 结束长按快进后，把倍速恢复到普通档位；有播放器实例时走统一接口。 */
function restorePlaybackRate() {
  const p = slotPlayer[activeSlot.value]
  if (p) {
    p.setRate(props.playbackRate)
    return
  }
  const el = activeVideo()
  if (el) el.playbackRate = props.playbackRate
}

/** 释放某个槽位上的播放器实例（互斥：同一槽位只持有一个 BasePlayerSession）。 */
function destroyPlayer(slot: 0 | 1) {
  if (slotPlayer[slot]) {
    slotPlayer[slot]!.dispose()
    slotPlayer[slot] = null
  }
  slotMode[slot] = null
}

function clearSlot(slot: 0 | 1) {
  slotLoadGen[slot]++
  disarmBufferingWatchdog()
  destroyPlayer(slot)
  slotSrc.value[slot] = ''
  slotToken.value[slot] = ''
  const v = videoRefs.value[slot]
  if (v) {
    v.pause()
    try {
      v.srcObject = null
    } catch {
      // ignore
    }
    v.removeAttribute('src')
    v.load()
  }
}

/** 把播放器实例的状态事件接到 UI 响应式状态；组件不直接感知具体引擎类型。 */
function wirePlayerEvents(slot: 0 | 1, player: BasePlayerSession, gen: number) {
  player.on('status', (status, err) => {
    if (slotLoadGen[slot] !== gen) return
    if (slot !== activeSlot.value) {
      if (status === 'ready' && slotToken.value[slot]) preloadReady.value = true
      return
    }
    switch (status) {
      case 'buffering':
        isBuffering.value = true
        if (hasPlayedOnce) armBufferingWatchdog()
        break
      case 'ready':
        isBuffering.value = false
        disarmBufferingWatchdog()
        break
      case 'playing':
        hasPlayedOnce = true
        isPlaying.value = true
        isBuffering.value = false
        streamError.value = ''
        disarmBufferingWatchdog()
        showHud(true)
        break
      case 'paused':
        isPlaying.value = false
        showHud(false)
        break
      case 'ended':
        isPlaying.value = false
        if (props.autoNext && hasNext.value) {
          emit('next', preloadReady.value)
        } else {
          showHud(false)
        }
        break
      case 'error':
        isBuffering.value = false
        if (!props.playError && slotSrc.value[slot]) {
          streamError.value = err?.message || '视频流加载失败，请点击重新解析'
        }
        break
    }
  })

  player.on('timeupdate', (cur, buf, dur) => {
    if (slotLoadGen[slot] !== gen || slot !== activeSlot.value) return
    const actual = streamOffsetSec.value + cur
    if (!isScrubbing.value) currentTime.value = actual
    if (dur > 0) duration.value = Math.max(duration.value, streamOffsetSec.value + dur)
    if (buf > 0) bufferedEnd.value = streamOffsetSec.value + buf
    emit('time-update', actual, duration.value)
    if (
      props.autoNext &&
      hasNext.value &&
      props.currentEpisode &&
      preloadRequestedFor.value !== props.currentEpisode.id &&
      (cur >= 2.5 || (duration.value > 0 && duration.value - actual <= 30))
    ) {
      preloadRequestedFor.value = props.currentEpisode.id
      emit('request-preload-next')
    }
  })

  player.on('duration', (d) => {
    if (slotLoadGen[slot] !== gen) return
    // 只采纳 active 槽的时长；standby 预载槽残留上一集缓冲，其 duration 事件不能把当前集时长顶高。
    if (slot !== activeSlot.value) return
    if (d > 0) duration.value = Math.max(duration.value, streamOffsetSec.value + d)
  })

  player.on('fatal', () => {
    if (slotLoadGen[slot] === gen) void recoverFromBuffering()
  })
}

async function loadIntoSlot(
  slot: 0 | 1,
  stream: StreamOption,
  snapshot: PlaybackSnapshot,
  forceMode?: PlayerMode | null,
) {
  const el = videoRefs.value[slot]
  if (!el) return
  const startSec = snapshot.position
  const autoplay = !snapshot.paused
  const gen = ++slotLoadGen[slot]
  destroyPlayer(slot)
  slotToken.value[slot] = stream.token

  // 激活槽位一律套用音量/静音偏好；仅后台预加载的备用槽位先静音。
  if (slot === activeSlot.value) {
    applyAudioPrefs(el)
  } else {
    el.muted = true
  }

  // 方案 B：虚拟可寻址 MP4，原生 <video>.src 直喂；后端按需回源解密样本，不建 MSE，
  // 浏览器按渐进 MP4 发字节 Range，原生拖动进度条。显式切换引擎时不接管，仍走工厂链路。
  if (!forceMode && stream.vmp4_url && !stream.audio_url) {
    const resume = startSec > 2 ? startSec : 0
    el.preload = 'auto'
    el.addEventListener('loadedmetadata', function onMeta() {
      el.removeEventListener('loadedmetadata', onMeta)
      if (resume > 0 && Number.isFinite(el.duration)) el.currentTime = resume
    })
    el.src = toMediaUrl(stream.vmp4_url)
    el.load()
    slotSrc.value[slot] = `vmp4://${stream.token}`
    slotMode[slot] = null
    if (slot === activeSlot.value) {
      streamOffsetSec.value = resume
      currentTime.value = resume
      bufferedEnd.value = resume
      duration.value = props.durationHint || props.currentEpisode?.duration_seconds || 0
      emit('mode-change', 'proxy')
      if (autoplay) {
        el.play().catch(() => {})
      } else {
        isPlaying.value = false
      }
    }
    return
  }

  // 工厂按偏好 / ffmpeg 可用性 / 流条件选择 direct 或 proxy 引擎；二者互斥。
  const player = createPlayer(el, stream, forceMode)
  if (player) {
    slotPlayer[slot] = player
    slotMode[slot] = player.mode
    wirePlayerEvents(slot, player, gen)
    try {
      if (slot === activeSlot.value) {
        streamOffsetSec.value = 0
        currentTime.value = startSec
        duration.value = props.durationHint || props.currentEpisode?.duration_seconds || 0
      }
      await player.start(startSec)
      if (slotLoadGen[slot] !== gen) {
        player.dispose()
        return
      }
      slotSrc.value[slot] = `${player.mode}://${stream.token}`
      if (slot === activeSlot.value) {
        emit('mode-change', player.mode)
        applyAudioPrefs(el)
        if (autoplay) {
          player.play()
        } else {
          // 切换前处于暂停：新会话保持暂停，不自动起播。
          isPlaying.value = false
        }
      }
      return
    } catch {
      if (slotLoadGen[slot] !== gen) {
        player.dispose()
        return
      }
      destroyPlayer(slot)
      // 引擎初始化失败（编码不支持 / CORS 等），落到原生标签直喂兜底
    }
  }

  // Fallback path: Server streaming proxy (/api/stream/{token})，原生 <video>.src 直喂
  const rawUrl = startSec > 2 ? buildSeekURL(stream.play_url, startSec) : stream.play_url
  const playUrl = toMediaUrl(rawUrl)
  slotSrc.value[slot] = rawUrl
  if (slot === activeSlot.value) {
    streamOffsetSec.value = startSec > 2 ? startSec : 0
    currentTime.value = startSec > 2 ? startSec : 0
    bufferedEnd.value = currentTime.value
    emit('mode-change', 'proxy')
  }
  el.preload = 'auto'
  el.src = playUrl
  el.load()
  if (slot === activeSlot.value) {
    applyAudioPrefs(el)
    if (autoplay) {
      el.play().catch(() => {})
    } else {
      isPlaying.value = false
    }
  }
}

// React to active stream changes (instant handover if preloaded in standby slot)
watch(
  () => props.activeStream,
  (stream) => {
    streamError.value = ''
    hasPlayedOnce = false
    disarmBufferingWatchdog()
    if (!stream) {
      clearSlot(0)
      clearSlot(1)
      isPlaying.value = false
      isBuffering.value = props.playLoading
      preloadReady.value = false
      currentTime.value = 0
      streamOffsetSec.value = 0
      duration.value = props.durationHint || 0
      bufferedEnd.value = 0
      return
    }

    const other = inactiveSlot.value
    const otherEl = videoRefs.value[other]
    const prevActive = activeSlot.value

    if (slotToken.value[other] === stream.token && otherEl && otherEl.readyState >= 2) {
      const oldEl = videoRefs.value[prevActive]
      if (oldEl) oldEl.pause()

      activeSlot.value = other
      preloadReady.value = false
      isBuffering.value = false
      streamOffsetSec.value = 0
      emit('mode-change', slotMode[other] || 'proxy')
      applyAudioPrefs(otherEl)
      if (props.resumeSeconds > 2 && props.resumeSeconds < (otherEl.duration || props.durationHint || Infinity) - 3) {
        otherEl.currentTime = props.resumeSeconds
      } else {
        otherEl.currentTime = 0
      }
      duration.value = Math.max(props.durationHint || 0, Number.isFinite(otherEl.duration) ? otherEl.duration : 0)
      currentTime.value = otherEl.currentTime
      otherEl.play().catch(() => {})

      clearSlot(prevActive)
      if (props.currentEpisode) {
        showToast(`第 ${props.currentEpisode.number} 集`)
      }
      showHud(true)
      return
    }

    const resumeAt = props.resumeSeconds > 2 ? props.resumeSeconds : 0
    pendingResumeSec = 0
    streamOffsetSec.value = 0
    currentTime.value = resumeAt
    duration.value = props.durationHint || props.currentEpisode?.duration_seconds || 0
    bufferedEnd.value = resumeAt
    isBuffering.value = true
    preloadReady.value = false
    clearSlot(other)

    void loadIntoSlot(activeSlot.value, stream, { paused: false, position: resumeAt })
  },
  { immediate: true },
)

// Preload standby slot once nextStream is resolved
watch(
  () => props.nextStream,
  (next) => {
    const standby = inactiveSlot.value
    preloadReady.value = false
    if (!next || !props.autoNext) {
      clearSlot(standby)
      return
    }
    if (slotToken.value[standby] === next.token) return
    void loadIntoSlot(standby, next, { paused: true, position: 0 })
  },
)

watch(
  () => props.playbackRate,
  (rate) => {
    const player = slotPlayer[activeSlot.value]
    if (player) {
      if (!holdSpeedActive.value) player.setRate(rate)
      return
    }
    const el = activeVideo()
    if (el && !holdSpeedActive.value) {
      el.playbackRate = rate
    }
  },
)

watch(
  () => [prefsStore.volume, prefsStore.muted],
  () => {
    const player = slotPlayer[activeSlot.value]
    if (player) {
      player.applyVolume(prefsStore.volume, prefsStore.muted)
      return
    }
    const el = activeVideo()
    if (el) {
      el.volume = prefsStore.volume
      el.muted = prefsStore.muted
    }
  },
)

watch(
  () => props.currentEpisode?.id,
  () => {
    preloadRequestedFor.value = ''
    drawerOpen.value = false
  },
)

function onLoadedMetadata(slot: 0 | 1) {
  const el = videoRefs.value[slot]
  if (!el || slot !== activeSlot.value) return
  if (slotPlayer[slot]) return // 播放器实例自行驱动起播与时长
  applyAudioPrefs(el)
  const elDur = Number.isFinite(el.duration) && el.duration > 0 ? streamOffsetSec.value + el.duration : 0
  duration.value = Math.max(props.durationHint || 0, props.currentEpisode?.duration_seconds || 0, elDur)
  if (pendingResumeSec > 2 && pendingResumeSec < (duration.value || Infinity) - 3) {
    el.currentTime = Math.max(0, pendingResumeSec - streamOffsetSec.value)
  }
  pendingResumeSec = 0
  el.play().catch(() => {
    // Mobile/iOS browsers block unmuted autoplay without a direct user gesture:
    // stop spinner and show play button so one tap starts playback cleanly.
    if (slot === activeSlot.value) {
      isBuffering.value = false
      isPlaying.value = false
      showHud(false)
    }
  })
}

function onCanPlay(slot: 0 | 1) {
  if (slot === activeSlot.value) {
    if (slotPlayer[slot]) return // 状态由播放器 ready 事件驱动
    isBuffering.value = false
    disarmBufferingWatchdog()
    const el = videoRefs.value[slot]
    if (el && Number.isFinite(el.duration) && el.duration > 0) {
      duration.value = Math.max(duration.value, streamOffsetSec.value + el.duration)
    }
  } else if (slotToken.value[slot]) {
    preloadReady.value = true
  }
}

function onWaiting(slot: 0 | 1) {
  if (slot !== activeSlot.value || slotPlayer[slot]) return
  isBuffering.value = true
  // 仅在已经播起来之后触发看门狗，避免首屏解析慢网被误降级
  if (hasPlayedOnce) armBufferingWatchdog()
}

function onPlaying(slot: 0 | 1) {
  if (slot !== activeSlot.value || slotPlayer[slot]) return
  hasPlayedOnce = true
  isPlaying.value = true
  isBuffering.value = false
  streamError.value = ''
  disarmBufferingWatchdog()
  showHud(true)
}

function onPause(slot: 0 | 1) {
  if (slot !== activeSlot.value || slotPlayer[slot]) return
  isPlaying.value = false
  showHud(false)
}

function onTimeUpdate(slot: 0 | 1) {
  if (slot !== activeSlot.value || slotPlayer[slot]) return
  const el = videoRefs.value[slot]
  if (!el) return
  const actual = streamOffsetSec.value + el.currentTime
  if (!isScrubbing.value) {
    currentTime.value = actual
  }
  if (Number.isFinite(el.duration) && el.duration > 0) {
    duration.value = Math.max(duration.value, streamOffsetSec.value + el.duration)
  }
  if (el.buffered.length > 0) {
    bufferedEnd.value = streamOffsetSec.value + el.buffered.end(el.buffered.length - 1)
  }
  emit('time-update', actual, duration.value)

  if (
    props.autoNext &&
    hasNext.value &&
    props.currentEpisode &&
    preloadRequestedFor.value !== props.currentEpisode.id &&
    (el.currentTime >= 2.5 || (duration.value > 0 && duration.value - actual <= 30))
  ) {
    preloadRequestedFor.value = props.currentEpisode.id
    emit('request-preload-next')
  }
}

function onEnded(slot: 0 | 1) {
  if (slot !== activeSlot.value || slotPlayer[slot]) return
  isPlaying.value = false
  if (props.autoNext && hasNext.value) {
    emit('next', preloadReady.value)
  } else {
    showHud(false)
  }
}

function onError(slot: 0 | 1) {
  if (slot !== activeSlot.value) {
    preloadReady.value = false
    return
  }
  const player = slotPlayer[slot]
  if (player && !player.isBlobMode && player.fallbackToBlob) {
    const gen = slotLoadGen[slot]
    const resumeAt = currentTime.value > 2 ? currentTime.value : 0
    isBuffering.value = true
    streamError.value = ''
    void player
      .fallbackToBlob(resumeAt)
      .then(() => {
        if (slotLoadGen[slot] !== gen) return
        const el = videoRefs.value[slot]
        if (el) {
          applyAudioPrefs(el)
          el.play().catch(() => {
            isBuffering.value = false
            isPlaying.value = false
            showHud(false)
          })
        }
      })
      .catch(() => {
        if (slotLoadGen[slot] !== gen) return
        isBuffering.value = false
        if (!props.playError && slotSrc.value[slot]) {
          streamError.value = '视频流加载失败，请点击重新解析'
        }
      })
    return
  }
  isBuffering.value = false
  if (!props.playError && slotSrc.value[slot]) {
    streamError.value = '视频流加载失败，请点击重新解析'
  }
}

function armBufferingWatchdog() {
  // 【测试期关闭】缓冲看门狗暂不 arm，避免 9s 后自动降级打断 proxy 回跳竞态复测；
  // 恢复时把定时器逻辑放回即可（fatal 事件触发的 recoverFromBuffering 不受影响）。
  disarmBufferingWatchdog()
}

function disarmBufferingWatchdog() {
  if (bufferingWatchdog) {
    clearTimeout(bufferingWatchdog)
    bufferingWatchdog = null
  }
}

/** 服务端代理兜底：交给后端解密流（/api/stream/{token}）。 */
function loadProxyFallback(slot: 0 | 1, stream: StreamOption, startSec: number) {
  const el = videoRefs.value[slot]
  if (!el) return
  destroyPlayer(slot)
  const rawUrl = startSec > 2 ? buildSeekURL(stream.play_url, startSec) : stream.play_url
  const playUrl = toMediaUrl(rawUrl)
  slotSrc.value[slot] = rawUrl
  if (slot === activeSlot.value) {
    streamOffsetSec.value = startSec > 2 ? startSec : 0
    currentTime.value = startSec > 2 ? startSec : 0
    bufferedEnd.value = currentTime.value
    emit('mode-change', 'proxy')
  }
  el.preload = 'auto'
  el.src = playUrl
  el.load()
  applyAudioPrefs(el)
  el.play().catch(() => {
    if (slot === activeSlot.value) {
      isBuffering.value = false
      isPlaying.value = false
      showHud(false)
    }
  })
}

/**
 * 缓冲恢复：直连 MSE 连续失败 / 长时间饥饿时，按「本地全量 Blob 解密 → 服务端代理流」顺序降级，
 * 两级都失败才报错，避免一直卡在“正在流式解密缓冲…”。
 */
async function recoverFromBuffering() {
  if (recovering) return
  const stream = props.activeStream
  const slot = activeSlot.value
  const el = videoRefs.value[slot]
  if (!stream || !el || props.playError) return
  recovering = true
  const gen = slotLoadGen[slot]
  const resumeAt = currentTime.value > 2 ? currentTime.value : 0
  const session = slotPlayer[slot]

  try {
    // 第一级：MSE 直连 → 本地全量下载并原地解密成干净 MP4 Blob（不依赖服务端 ffmpeg）
    if (session && !session.isBlobMode && session.fallbackToBlob) {
      try {
        await session.fallbackToBlob(resumeAt)
        if (slotLoadGen[slot] !== gen) return
        applyAudioPrefs(el)
        el.play().catch(() => {})
        return
      } catch {
        // 全量 Blob 不可用（文件过大 / 解密失败），继续第二级
      }
    }
    // 第二级：服务端代理解密流
    if (slotLoadGen[slot] === gen) {
      loadProxyFallback(slot, stream, resumeAt)
    }
  } catch {
    if (!props.playError && slotSrc.value[slot]) {
      streamError.value = '视频流加载失败，请点击重新解析'
    }
  } finally {
    recovering = false
  }
}

function togglePlay(withFeedback = false) {
  const player = slotPlayer[activeSlot.value]
  const el = activeVideo()
  if (!el) return
  if (el.paused) {
    if (player) player.play()
    else el.play().catch(() => {})
    if (withFeedback) showToast('继续播放', 700)
  } else {
    if (player) player.pause()
    else el.pause()
    if (withFeedback) showToast('已暂停', 700)
  }
  showHud(true)
}

function triggerPrev() {
  if (!hasPrev.value) {
    showToast('已经是第 1 集')
    return
  }
  emit('prev')
}

function triggerNext() {
  if (!hasNext.value) {
    showToast('已经是最后一集')
    return
  }
  emit('next', preloadReady.value)
}

// Desktop: single click toggles play/pause; double click toggles fullscreen
// Touch: single tap toggles HUD; double tap toggles play/pause; vertical swipe in fullscreen switches episodes
function onStageClick(e: MouseEvent) {
  if (drawerOpen.value) {
    drawerOpen.value = false
    return
  }
  // Ignore synthesized click right after touch gesture
  if (touchMoved) {
    touchMoved = false
    return
  }

  // Detect touch via pointer / recent touch
  const isTouchLike = (e as PointerEvent).pointerType === 'touch' || Date.now() - lastTouchTapAt < 400
  if (isTouchLike) {
    if (hudVisible.value && isPlaying.value) {
      hudVisible.value = false
    } else {
      showHud(true)
    }
    return
  }

  if (clickTimer) {
    clearTimeout(clickTimer)
    clickTimer = null
    toggleFullscreen()
    return
  }

  clickTimer = setTimeout(() => {
    clickTimer = null
    togglePlay(true)
  }, 210)
}

function onStageWheel(e: WheelEvent) {
  // Ignore horizontal gestures or pinch-to-zoom (ctrlKey)
  if (e.ctrlKey || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return
  // Let fullscreen episode drawer scroll freely
  if (drawerOpen.value) return

  e.preventDefault()

  const now = performance.now()
  if (now < wheelCooldownUntil) {
    return
  }

  // Normalize line/page wheel deltas to pixel-like units
  let dy = e.deltaY
  if (e.deltaMode === 1) dy *= 32
  else if (e.deltaMode === 2) dy *= 300

  // Reset accumulator if direction reversed
  if ((wheelAccum > 0 && dy < 0) || (wheelAccum < 0 && dy > 0)) {
    wheelAccum = 0
  }
  wheelAccum += dy

  if (wheelResetTimer) clearTimeout(wheelResetTimer)
  wheelResetTimer = setTimeout(() => {
    wheelAccum = 0
  }, 240)

  const threshold = isFullscreen.value ? 85 : 100
  if (wheelAccum >= threshold) {
    wheelAccum = 0
    wheelCooldownUntil = now + 650
    triggerNext()
  } else if (wheelAccum <= -threshold) {
    wheelAccum = 0
    wheelCooldownUntil = now + 650
    triggerPrev()
  }
}

function onTouchStart(e: TouchEvent) {
  if (e.touches.length !== 1) return
  touchStartY = e.touches[0].clientY
  touchStartX = e.touches[0].clientX
  touchMoved = false
}

function onTouchEnd(e: TouchEvent) {
  if (!e.changedTouches.length) return
  const dy = e.changedTouches[0].clientY - touchStartY
  const dx = e.changedTouches[0].clientX - touchStartX

  // Vertical swipe in fullscreen switches episodes like short-drama apps
  if (isFullscreen.value && Math.abs(dy) > 65 && Math.abs(dy) > Math.abs(dx) * 1.4) {
    touchMoved = true
    if (dy < 0) triggerNext()
    else triggerPrev()
    return
  }

  // Double-tap on touch toggles play/pause
  if (Math.abs(dy) < 15 && Math.abs(dx) < 15) {
    const now = Date.now()
    if (now - lastTouchTapAt < 280) {
      lastTouchTapAt = 0
      touchMoved = true
      togglePlay(true)
    } else {
      lastTouchTapAt = now
    }
  }
}

// Progress bar scrubbing with pointer capture
function timeFromClientX(clientX: number): { time: number; pct: number } {
  const bar = progressBarRef.value
  if (!bar || !duration.value) return { time: 0, pct: 0 }
  const rect = bar.getBoundingClientRect()
  const ratio = Math.min(1, Math.max(0, (clientX - rect.left) / rect.width))
  return { time: ratio * duration.value, pct: ratio * 100 }
}

function onProgressPointerDown(e: PointerEvent) {
  if (!duration.value) return
  isScrubbing.value = true
  const { time, pct } = timeFromClientX(e.clientX)
  scrubTime.value = time
  hoverTime.value = time
  hoverPct.value = pct
  ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
  showHud(false)
}

function onProgressPointerMove(e: PointerEvent) {
  if (!duration.value) return
  const { time, pct } = timeFromClientX(e.clientX)
  hoverTime.value = time
  hoverPct.value = pct
  if (isScrubbing.value) {
    scrubTime.value = time
  }
}

function buildSeekURL(baseUrl: string, startSec: number): string {
  const sep = baseUrl.includes('?') ? '&' : '?'
  return `${baseUrl}${sep}start=${startSec.toFixed(1)}`
}

function canSeekNatively(el: HTMLVideoElement, localTarget: number): boolean {
  if (localTarget < 0) return false
  // Check if target is within browser's advertised seekable range AND either full file is seekable
  // (cached/clear Range stream where seekable.end covers near full duration) or already buffered.
  let inSeekable = false
  for (let i = 0; i < el.seekable.length; i++) {
    if (localTarget >= el.seekable.start(i) - 0.1 && localTarget <= el.seekable.end(i) + 0.1) {
      inSeekable = true
      break
    }
  }
  if (!inSeekable) return false

  // If browser has already buffered that target timestamp in memory, seeking is instant & safe.
  for (let i = 0; i < el.buffered.length; i++) {
    if (localTarget >= el.buffered.start(i) - 0.1 && localTarget <= el.buffered.end(i) - 0.15) {
      return true
    }
  }

  // If the entire stream has a finite known duration matching seekable end (cached Range MP4),
  // native HTTP Range seeking works across the whole video.
  const fullSeekable =
    Number.isFinite(el.duration) &&
    el.duration > 0 &&
    el.seekable.length > 0 &&
    el.seekable.end(el.seekable.length - 1) >= el.duration - 0.5 &&
    streamOffsetSec.value === 0
  return fullSeekable
}

function seekTo(targetSec: number) {
  const el = activeVideo()
  const stream = props.activeStream
  if (!el || !stream) return

  const maxT = duration.value > 0 ? Math.max(0, duration.value - 0.5) : Infinity
  const clamped = Math.min(maxT, Math.max(0, targetSec))

  // 播放器实例（direct / proxy）内部自行处理 seek：直连走 Range 取目标 GOP，
  // 代理走分片定位；组件只调用统一的 seekTo，不感知具体引擎。
  const player = slotPlayer[activeSlot.value]
  if (player) {
    player.seekTo(clamped)
    currentTime.value = clamped
    showHud(true)
    return
  }

  const localTarget = clamped - streamOffsetSec.value
  if (canSeekNatively(el, localTarget)) {
    el.currentTime = localTarget
    currentTime.value = clamped
    showHud(true)
    return
  }

  // Fallback to server-side fast input seek (?start=N) for server-proxied streams
  const wasPaused = el.paused
  // 回退到原生标签直喂前，先销毁当前播放器实例，避免后台继续拉流
  destroyPlayer(activeSlot.value)
  streamOffsetSec.value = clamped
  currentTime.value = clamped
  bufferedEnd.value = clamped
  isBuffering.value = true
  const nextRaw = clamped > 0.5 ? buildSeekURL(stream.play_url, clamped) : stream.play_url
  const nextUrl = toMediaUrl(nextRaw)
  slotSrc.value[activeSlot.value] = nextRaw
  el.src = nextUrl
  el.load()
  if (!wasPaused) {
    el.play().catch(() => {})
  }
  showHud(true)
}

function onProgressPointerUp(e: PointerEvent) {
  if (!isScrubbing.value) return
  const { time } = timeFromClientX(e.clientX)
  isScrubbing.value = false
  seekTo(time)
}

function onProgressPointerLeave() {
  if (!isScrubbing.value) {
    hoverTime.value = null
  }
}

function seekRelative(deltaSec: number) {
  const el = activeVideo()
  if (!el) return
  const base = streamOffsetSec.value + el.currentTime
  seekTo(base + deltaSec)
  showToast(deltaSec > 0 ? `快进 ${deltaSec}s` : `快退 ${Math.abs(deltaSec)}s`)
}

function adjustVolume(delta: number) {
  const base = prefsStore.muted ? 0 : prefsStore.volume
  const next = Math.round(Math.min(1, Math.max(0, base + delta)) * 100) / 100
  prefsStore.volume = next
  prefsStore.muted = next === 0
  showToast(prefsStore.muted ? '已静音' : `音量 ${Math.round(next * 100)}%`)
  showHud(true)
}

function toggleMute() {
  prefsStore.muted = !prefsStore.muted
  if (!prefsStore.muted && prefsStore.volume === 0) {
    prefsStore.volume = 0.5
  }
  showToast(prefsStore.muted ? '已静音' : `音量 ${Math.round(prefsStore.volume * 100)}%`)
  showHud(true)
}

function onVolumeInput(e: Event) {
  const val = Number((e.target as HTMLInputElement).value)
  prefsStore.volume = val
  prefsStore.muted = val === 0
}

async function togglePiP() {
  const el = activeVideo()
  if (!el || !pipSupported) return
  try {
    if (document.pictureInPictureElement) {
      await document.exitPictureInPicture()
    } else if (el.requestPictureInPicture) {
      await el.requestPictureInPicture()
    }
  } catch {
    showToast('当前浏览器不支持画中画')
  }
}

function toggleWebFullscreen() {
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {})
  }
  isPseudoFullscreen.value = !isPseudoFullscreen.value
  if (!isPseudoFullscreen.value) {
    drawerOpen.value = false
    document.body.style.overflow = ''
  } else {
    document.body.style.overflow = 'hidden'
  }
  showHud(true)
}

async function toggleFullscreen() {
  const container = stageRef.value
  if (!container) return

  if (isPseudoFullscreen.value) {
    isPseudoFullscreen.value = false
    drawerOpen.value = false
    document.body.style.overflow = ''
    showHud(true)
    return
  }

  if (document.fullscreenElement) {
    try {
      await document.exitFullscreen()
    } catch {
      isNativeFullscreen.value = false
    }
    return
  }

  if (typeof container.requestFullscreen === 'function') {
    try {
      const req = Promise.resolve(container.requestFullscreen())
      const timeout = new Promise<'timeout'>((resolve) => setTimeout(() => resolve('timeout'), 350))
      await Promise.race([req, timeout])
      if (document.fullscreenElement === container) {
        isNativeFullscreen.value = true
        showHud(true)
        return
      }
    } catch {
      // Fall through to CSS pseudo-fullscreen
    }
  }

  isPseudoFullscreen.value = true
  document.body.style.overflow = 'hidden'
  showHud(true)
}

function onFullscreenChange() {
  isNativeFullscreen.value = document.fullscreenElement === stageRef.value
  if (!isNativeFullscreen.value) {
    drawerOpen.value = false
  }
  showHud(true)
}

function onKeydown(e: KeyboardEvent) {
  const tag = (e.target as HTMLElement | null)?.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return

  switch (e.key) {
    case ' ':
    case 'k':
    case 'K':
      e.preventDefault()
      if (document.activeElement instanceof HTMLButtonElement) {
        document.activeElement.blur()
      }
      togglePlay(true)
      break
    case 'ArrowLeft':
      e.preventDefault()
      if (e.shiftKey) triggerPrev()
      else seekRelative(-5)
      break
    case 'ArrowRight':
      e.preventDefault()
      if (e.shiftKey) {
        triggerNext()
        break
      }
      if (!e.repeat) {
        holdRightTimer = setTimeout(() => {
          holdSpeedActive.value = true
          const p = slotPlayer[activeSlot.value]
          if (p) p.setRate(2)
          else {
            const el = activeVideo()
            if (el) el.playbackRate = 2
          }
        }, 320)
      }
      break
    case 'ArrowDown':
      if (isFullscreen.value || e.shiftKey) {
        e.preventDefault()
        triggerNext()
      }
      break
    case 'ArrowUp':
      if (isFullscreen.value || e.shiftKey) {
        e.preventDefault()
        triggerPrev()
      }
      break
    case 'PageDown':
    case 'n':
    case 'N':
      e.preventDefault()
      triggerNext()
      break
    case 'PageUp':
    case 'p':
    case 'P':
      e.preventDefault()
      triggerPrev()
      break
    case 'm':
    case 'M':
      e.preventDefault()
      toggleMute()
      break
    case '=':
    case '+':
      e.preventDefault()
      adjustVolume(0.1)
      break
    case '-':
    case '_':
      e.preventDefault()
      adjustVolume(-0.1)
      break
    case 'f':
    case 'F':
      e.preventDefault()
      toggleFullscreen()
      break
    case 'w':
    case 'W':
      e.preventDefault()
      toggleWebFullscreen()
      break
    case 'd':
    case 'D':
      e.preventDefault()
      emit('update:danmakuEnabled', !props.danmakuEnabled)
      showToast(!props.danmakuEnabled ? '弹幕已开启' : '弹幕已关闭')
      break
    case 'Escape':
      if (drawerOpen.value) {
        drawerOpen.value = false
      } else if (isPseudoFullscreen.value) {
        isPseudoFullscreen.value = false
        document.body.style.overflow = ''
      }
      break
  }
}

function onKeyup(e: KeyboardEvent) {
  if (e.key === 'ArrowRight') {
    if (holdRightTimer) {
      clearTimeout(holdRightTimer)
      holdRightTimer = null
    }
    if (holdSpeedActive.value) {
      holdSpeedActive.value = false
      restorePlaybackRate()
    } else if (!e.shiftKey) {
      const tag = (e.target as HTMLElement | null)?.tagName
      if (tag !== 'INPUT' && tag !== 'TEXTAREA' && tag !== 'SELECT') {
        seekRelative(5)
      }
    }
  }
}

function getCurrentTime(): number {
  const el = activeVideo()
  if (el) return streamOffsetSec.value + el.currentTime
  return currentTime.value || 0
}

/** 当前激活槽位所用引擎（无实例时为 null，表示原生标签直喂兜底）。 */
function currentMode(): PlayerMode | null {
  return slotMode[activeSlot.value]
}

/**
 * 动态切换播放引擎（direct ↔ proxy）。两类引擎互斥：切换前先 dispose 旧实例释放资源，
 * 再按指定引擎重建，并从当前播放位置续播。
 */
function switchEngine(mode: PlayerMode): void {
  const stream = props.activeStream
  if (!stream) return
  const slot = activeSlot.value
  const current = slotPlayer[slot]
  if (current && current.mode === mode) return

  // ffmpeg 明确不可用时禁止强制走后端代理，回退前端直连；null（未知）不锁死。
  const ffmpegOk = runtimeStore.value.ffmpegAvailable !== false
  let target: PlayerMode = mode
  if (target === 'proxy' && !ffmpegOk) {
    target = 'direct'
    prefsStore.playbackMode = 'direct'
  }

  // 清掉上一轮的错误态 / 播放标记 / 看门狗，避免残留遮罩或饥饿降级
  streamError.value = ''
  hasPlayedOnce = false
  disarmBufferingWatchdog()
  isBuffering.value = true
  // 长按 2x 是临时态，切引擎时归位到正常倍速；画中画随旧会话退出，避免绑定悬在重建流上。
  resetHoldSpeed()
  if (document.pictureInPictureElement) {
    void document.exitPictureInPicture().catch(() => {})
  }

  // 拆除旧实例前先采集感知快照：暂停/播放意图 + 播放位置。
  // 倍速、音量/静音由 loadIntoSlot 内的 applyAudioPrefs 按偏好恢复；缓冲/解密会话不恢复。
  const oldEl = videoRefs.value[slot]
  const snapshot: PlaybackSnapshot = {
    paused: oldEl ? oldEl.paused : false,
    position:
      oldEl && Number.isFinite(oldEl.currentTime) && oldEl.currentTime > 0
        ? oldEl.currentTime
        : Math.max(0, currentTime.value),
  }
  // 先释放旧实例（中止在途请求、关闭 MSE、解绑事件），再重建
  destroyPlayer(slot)
  void loadIntoSlot(slot, stream, snapshot, target)
}

defineExpose({ getCurrentTime, currentMode, switchEngine })

function resetHoldSpeed() {
  if (holdRightTimer) {
    clearTimeout(holdRightTimer)
    holdRightTimer = null
  }
  if (holdSpeedActive.value) {
    holdSpeedActive.value = false
    restorePlaybackRate()
  }
}

onMounted(() => {
  document.addEventListener('fullscreenchange', onFullscreenChange)
  window.addEventListener('keydown', onKeydown)
  window.addEventListener('keyup', onKeyup)
  window.addEventListener('blur', resetHoldSpeed)
  if (props.activeStream) {
    const cur = activeSlot.value
    const el = videoRefs.value[cur]
    if (el && !slotSrc.value[cur]) {
      const resumeAt = props.resumeSeconds > 2 ? props.resumeSeconds : 0
      isBuffering.value = true
      void loadIntoSlot(cur, props.activeStream, { paused: false, position: resumeAt })
    }
  }
})

onBeforeUnmount(() => {
  if (hudTimer) clearTimeout(hudTimer)
  if (toastTimer) clearTimeout(toastTimer)
  if (clickTimer) clearTimeout(clickTimer)
  if (holdRightTimer) clearTimeout(holdRightTimer)
  if (wheelResetTimer) clearTimeout(wheelResetTimer)
  disarmBufferingWatchdog()
  document.removeEventListener('fullscreenchange', onFullscreenChange)
  window.removeEventListener('keydown', onKeydown)
  window.removeEventListener('keyup', onKeyup)
  window.removeEventListener('blur', resetHoldSpeed)
  document.body.style.overflow = ''
  clearSlot(0)
  clearSlot(1)
})
</script>

<template>
  <div
    ref="stageRef"
    class="stage-shell"
    :class="{
      portrait: isVertical && !isFullscreen,
      landscape: !isVertical && !isFullscreen,
      fullscreen: isFullscreen,
      'pseudo-fs': isPseudoFullscreen,
      'hud-hidden': !hudVisible && isPlaying && !drawerOpen && !isScrubbing,
    }"
    @mousemove="showHud(true)"
    @mouseleave="isPlaying && !drawerOpen && !isScrubbing && (hudVisible = false)"
  >
    <div
      class="stage-frame"
      @click="onStageClick"
      @wheel="onStageWheel"
      @touchstart.passive="onTouchStart"
      @touchend.passive="onTouchEnd"
    >
      <!-- Dual video slots for seamless next-episode handover -->
      <video
        v-for="idx in ([0, 1] as const)"
        :key="idx"
        :ref="(el) => setVideoRef(idx, el)"
        class="video-el"
        :class="{ active: activeSlot === idx, standby: activeSlot !== idx }"
        playsinline
        webkit-playsinline
        @loadedmetadata="onLoadedMetadata(idx)"
        @loadeddata="onCanPlay(idx)"
        @canplay="onCanPlay(idx)"
        @waiting="onWaiting(idx)"
        @playing="onPlaying(idx)"
        @pause="onPause(idx)"
        @timeupdate="onTimeUpdate(idx)"
        @ended="onEnded(idx)"
        @error="onError(idx)"
      />

      <!-- Danmaku stays visible even in fullscreen -->
      <DanmakuLayer
        :items="danmakuList"
        :current-time-sec="currentTime"
        :playing="isPlaying"
        :enabled="danmakuEnabled"
      />

      <!-- Hold 2x speed indicator -->
      <div v-if="holdSpeedActive" class="osd-pill speed-pill">2.0x 快进中</div>

      <!-- Transient action feedback toast (volume, seek, episode switch) -->
      <div v-else-if="toastText" class="osd-pill">{{ toastText }}</div>

      <!-- Loading / Error Overlay -->
      <div
        v-if="playLoading || (isBuffering && !playError && !streamError)"
        class="stage-overlay"
        @click.stop
        @touchstart.stop
        @touchend.stop
      >
        <Loader2 :size="28" class="spin" />
        <span>
          {{
            playLoading
              ? '正在解析播放地址…'
              : activeStream?.protected
                ? '正在流式解密缓冲…'
                : '正在缓冲视频流…'
          }}
        </span>
      </div>

      <div
        v-else-if="playError || streamError"
        class="stage-overlay error-overlay"
        @click.stop
        @touchstart.stop
        @touchend.stop
      >
        <p>{{ playError || streamError }}</p>
        <button class="btn btn-primary btn-sm" @click="emit('retry')">
          <RefreshCw :size="14" />
          重新解析
        </button>
      </div>

      <!-- Top HUD bar -->
      <div
        class="hud-top"
        :class="{ visible: hudVisible || !isPlaying }"
        @click.stop
        @touchstart.stop
        @touchend.stop
      >
        <div class="hud-title-wrap">
          <span class="hud-title">{{ seriesTitle }}</span>
          <span v-if="currentEpisode" class="hud-ep">
            第 {{ currentEpisode.number }} 集 / 共 {{ episodes.length }} 集
          </span>
        </div>
        <div class="hud-top-right">
          <span v-if="preloadReady && hasNext && autoNext" class="preload-pill">下集已就绪</span>
          <span v-if="isFullscreen" class="fs-hint hide-xs">滚轮 / ↑↓ 切集 · Space 暂停 · Esc 退出</span>
          <button
            v-if="isFullscreen"
            class="hud-btn"
            title="退出全屏 (Esc)"
            @click="toggleFullscreen"
          >
            <Minimize :size="17" />
          </button>
        </div>
      </div>

      <!-- Center play button when paused -->
      <button
        v-if="!isPlaying && !playLoading && !isBuffering && !playError && !streamError && activeStream"
        class="center-play"
        aria-label="播放"
        @click.stop="togglePlay()"
        @touchstart.stop
        @touchend.stop
      >
        <Play :size="28" fill="currentColor" />
      </button>

      <!-- Bottom HUD Control Bar -->
      <div
        class="hud-bottom"
        :class="{ visible: hudVisible || !isPlaying || isScrubbing }"
        @click.stop
        @touchstart.stop
        @touchend.stop
      >
        <div
          ref="progressBarRef"
          class="progress-hit"
          @pointerdown="onProgressPointerDown"
          @pointermove="onProgressPointerMove"
          @pointerup="onProgressPointerUp"
          @pointercancel="onProgressPointerUp"
          @pointerleave="onProgressPointerLeave"
        >
          <div v-if="hoverTime !== null && duration > 0" class="progress-tooltip" :style="{ left: `${hoverPct}%` }">
            {{ formatDuration(hoverTime) || '0:00' }}
          </div>
          <div class="progress-track" :class="{ scrubbing: isScrubbing }">
            <div class="progress-buf" :style="{ width: `${bufferedPct}%` }" />
            <div class="progress-cur" :style="{ width: `${progressPct}%` }" />
            <div class="progress-thumb" :style="{ left: `${progressPct}%` }" />
          </div>
        </div>

        <div class="hud-row">
          <div class="hud-left">
            <button
              class="hud-btn"
              :disabled="!hasPrev"
              title="上一集 (全屏 ↑ / P)"
              aria-label="上一集"
              @click="triggerPrev"
            >
              <SkipBack :size="18" />
            </button>
            <button
              class="hud-btn"
              title="播放 / 暂停 (Space)"
              aria-label="播放或暂停"
              @click="togglePlay()"
            >
              <Pause v-if="isPlaying" :size="19" />
              <Play v-else :size="19" fill="currentColor" />
            </button>
            <button
              class="hud-btn"
              :disabled="!hasNext"
              title="下一集 (全屏 ↓ / N)"
              aria-label="下一集"
              @click="triggerNext"
            >
              <SkipForward :size="18" />
            </button>

            <span class="time-text">
              {{ formatDuration(displayTime) || '0:00' }} / {{ formatDuration(duration) || '0:00' }}
            </span>
          </div>

          <div class="hud-right">
            <button
              class="hud-btn hud-text-btn"
              :class="{ active: danmakuEnabled }"
              title="弹幕开关 (D)"
              @click="emit('update:danmakuEnabled', !danmakuEnabled)"
            >
              <MessageSquareText :size="16" />
              <span class="hide-xs">{{ danmakuEnabled ? '弹幕开' : '弹幕关' }}</span>
            </button>

            <select
              v-if="streams.length"
              class="hud-select hide-xs-inline"
              aria-label="清晰度"
              :value="selectedToken"
              @change="emit('switch-quality', ($event.target as HTMLSelectElement).value)"
            >
              <option v-for="s in streams" :key="s.token" :value="s.token">
                {{ s.definition }}
              </option>
            </select>

            <select
              class="hud-select hide-xs-inline"
              aria-label="倍速"
              :value="playbackRate"
              @change="emit('update:playbackRate', Number(($event.target as HTMLSelectElement).value))"
            >
              <option :value="0.75">0.75x</option>
              <option :value="1">1.0x</option>
              <option :value="1.25">1.25x</option>
              <option :value="1.5">1.5x</option>
              <option :value="2">2.0x</option>
            </select>

            <button
              v-if="isFullscreen && episodes.length > 1"
              class="hud-btn hud-text-btn"
              :class="{ active: drawerOpen }"
              title="全屏选集"
              @click="drawerOpen = !drawerOpen"
            >
              <ListVideo :size="16" />
              <span>选集</span>
            </button>

            <div class="vol-wrap hide-xs">
              <button class="hud-btn" title="静音 (M)" aria-label="静音切换" @click="toggleMute">
                <VolumeX v-if="prefsStore.muted || prefsStore.volume === 0" :size="17" />
                <Volume2 v-else :size="17" />
              </button>
              <input
                type="range"
                min="0"
                max="1"
                step="0.05"
                :value="prefsStore.muted ? 0 : prefsStore.volume"
                class="vol-slider"
                aria-label="音量"
                @input="onVolumeInput"
              />
            </div>

            <button
              v-if="pipSupported"
              class="hud-btn hide-xs"
              title="画中画"
              aria-label="画中画"
              @click="togglePiP"
            >
              <PictureInPicture2 :size="16" />
            </button>

            <button
              class="hud-btn hide-xs"
              :class="{ active: isPseudoFullscreen }"
              :title="isPseudoFullscreen ? '退出网页全屏 (W)' : '网页全屏 (W)'"
              aria-label="网页全屏"
              @click="toggleWebFullscreen"
            >
              <Monitor :size="17" />
            </button>

            <button
              class="hud-btn"
              :title="isFullscreen ? '退出全屏 (F)' : '全屏播放 (F)'"
              aria-label="全屏切换"
              @click="toggleFullscreen"
            >
              <Minimize v-if="isFullscreen" :size="18" />
              <Maximize v-else :size="18" />
            </button>
          </div>
        </div>
      </div>

      <!-- Fullscreen slide-over episode drawer -->
      <aside v-if="isFullscreen && drawerOpen" class="fs-drawer" @click.stop @wheel.stop @touchstart.stop @touchend.stop>
        <div class="fs-drawer-head">
          <span>选集 ({{ episodes.length }})</span>
          <button class="hud-btn" @click="drawerOpen = false" aria-label="关闭选集">
            <X :size="16" />
          </button>
        </div>
        <div class="fs-ep-grid">
          <button
            v-for="ep in episodes"
            :key="ep.id"
            class="fs-ep-btn"
            :class="{ active: currentEpisode?.id === ep.id, disabled: !ep.playable }"
            :disabled="!ep.playable"
            @click="emit('select-episode', ep); drawerOpen = false"
          >
            {{ ep.number }}
          </button>
        </div>
      </aside>
    </div>
  </div>
</template>

<style scoped>
.stage-shell {
  width: 100%;
  background: #050507;
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  overflow: hidden;
  user-select: none;
}

.stage-shell.fullscreen {
  border: none;
  border-radius: 0;
  width: 100vw;
  height: 100vh;
  background: #000;
}

.stage-shell.fullscreen .stage-frame {
  width: 100%;
  height: 100%;
  max-height: none;
  aspect-ratio: auto;
}

.stage-shell.pseudo-fs {
  position: fixed;
  inset: 0;
  z-index: 999;
  width: 100vw;
  height: 100dvh;
}

.stage-shell.hud-hidden {
  cursor: none;
}

.stage-frame {
  position: relative;
  width: 100%;
  height: 100%;
  background: #000;
  overflow: hidden;
  cursor: pointer;
}

.stage-shell.portrait .stage-frame {
  height: min(72vh, 700px);
  min-height: 420px;
}

@media (max-width: 640px) {
  .stage-shell.portrait .stage-frame {
    height: min(64vh, 560px);
    min-height: 360px;
  }
}

.stage-shell.landscape .stage-frame {
  aspect-ratio: 16 / 9;
  max-height: 74vh;
}

.video-el {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: contain;
  background: #000;
}

.video-el.active {
  opacity: 1;
  z-index: 1;
}

.video-el.standby {
  opacity: 0;
  pointer-events: none;
  z-index: 0;
}

.osd-pill {
  position: absolute;
  top: 56px;
  left: 50%;
  transform: translateX(-50%);
  padding: 6px 14px;
  border-radius: 999px;
  background: rgba(12, 13, 16, 0.8);
  border: 1px solid rgba(255, 255, 255, 0.14);
  color: #fff;
  font-size: 13px;
  font-weight: 500;
  z-index: 14;
  pointer-events: none;
  white-space: nowrap;
}

.speed-pill {
  color: #fde68a;
  border-color: rgba(245, 165, 36, 0.45);
}

.stage-overlay {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  background: rgba(8, 9, 12, 0.72);
  color: #fff;
  font-size: 14px;
  z-index: 12;
  padding: 20px;
  text-align: center;
}

.error-overlay p {
  margin: 0;
  max-width: 380px;
  color: #fca5a5;
}

.spin {
  animation: spin 1s linear infinite;
}

@keyframes spin {
  to {
    transform: rotate(360deg);
  }
}

.center-play {
  position: absolute;
  top: 50%;
  left: 50%;
  transform: translate(-50%, -50%);
  width: 60px;
  height: 60px;
  border-radius: 50%;
  background: rgba(12, 13, 16, 0.72);
  border: 1px solid rgba(255, 255, 255, 0.2);
  color: #fff;
  display: flex;
  align-items: center;
  justify-content: center;
  padding-left: 4px;
  z-index: 9;
  transition: transform 0.15s, background-color 0.15s;
}

.center-play:hover {
  background: rgba(229, 72, 77, 0.9);
  transform: translate(-50%, -50%) scale(1.06);
}

.hud-top,
.hud-bottom {
  position: absolute;
  left: 0;
  right: 0;
  z-index: 10;
  opacity: 0;
  pointer-events: none;
  transition: opacity 0.2s ease;
  cursor: default;
}

.hud-top.visible,
.hud-bottom.visible {
  opacity: 1;
  pointer-events: auto;
}

.hud-top {
  top: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px 24px;
  background: linear-gradient(180deg, rgba(0, 0, 0, 0.75), transparent);
}

.hud-title-wrap {
  display: flex;
  align-items: baseline;
  gap: 10px;
  min-width: 0;
}

.hud-title {
  font-size: 14px;
  font-weight: 600;
  color: #fff;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.hud-ep {
  font-size: 12px;
  color: rgba(255, 255, 255, 0.78);
  white-space: nowrap;
  flex-shrink: 0;
}

.hud-top-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.fs-hint {
  font-size: 11px;
  color: rgba(255, 255, 255, 0.65);
  white-space: nowrap;
}

.preload-pill {
  font-size: 11px;
  padding: 2px 8px;
  border-radius: 999px;
  background: rgba(48, 164, 108, 0.28);
  border: 1px solid rgba(48, 164, 108, 0.55);
  color: #a7f3d0;
  white-space: nowrap;
}

.hud-bottom {
  bottom: 0;
  padding: 20px 14px 10px;
  background: linear-gradient(0deg, rgba(0, 0, 0, 0.86) 0%, rgba(0, 0, 0, 0.45) 65%, transparent 100%);
}

.progress-hit {
  position: relative;
  padding: 8px 0;
  cursor: pointer;
  touch-action: none;
}

.progress-tooltip {
  position: absolute;
  bottom: 20px;
  transform: translateX(-50%);
  padding: 2px 6px;
  border-radius: 4px;
  background: rgba(12, 13, 16, 0.88);
  color: #fff;
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  pointer-events: none;
  white-space: nowrap;
}

.progress-track {
  position: relative;
  height: 4px;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.24);
  transition: height 0.12s;
}

.progress-hit:hover .progress-track,
.progress-track.scrubbing {
  height: 6px;
}

.progress-buf {
  position: absolute;
  inset: 0 auto 0 0;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.36);
}

.progress-cur {
  position: absolute;
  inset: 0 auto 0 0;
  border-radius: 999px;
  background: var(--accent);
}

.progress-thumb {
  position: absolute;
  top: 50%;
  width: 12px;
  height: 12px;
  border-radius: 50%;
  background: #fff;
  transform: translate(-50%, -50%) scale(0);
  transition: transform 0.12s;
  pointer-events: none;
}

.progress-hit:hover .progress-thumb,
.progress-track.scrubbing .progress-thumb {
  transform: translate(-50%, -50%) scale(1);
}

.hud-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 2px;
}

.hud-left,
.hud-right {
  display: flex;
  align-items: center;
  gap: 4px;
}

.hud-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 32px;
  min-width: 32px;
  padding: 0 6px;
  border-radius: 6px;
  color: rgba(255, 255, 255, 0.92);
  font-size: 12px;
  transition: background-color 0.15s, color 0.15s;
}

.hud-btn:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.14);
  color: #fff;
}

.hud-btn:disabled {
  opacity: 0.35;
  cursor: not-allowed;
}

.hud-btn.active {
  color: #ff7b7f;
}

.hud-text-btn {
  padding: 0 8px;
}

.time-text {
  font-size: 12px;
  color: rgba(255, 255, 255, 0.85);
  margin-left: 4px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.hud-select {
  height: 28px;
  padding: 0 6px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: rgba(12, 13, 16, 0.72);
  color: #fff;
  font-size: 12px;
  outline: none;
  cursor: pointer;
}

.vol-wrap {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.vol-slider {
  width: 62px;
  accent-color: var(--accent);
  cursor: pointer;
}

.fs-drawer {
  position: absolute;
  top: 0;
  right: 0;
  bottom: 0;
  width: min(300px, 82vw);
  background: rgba(14, 16, 22, 0.94);
  backdrop-filter: blur(12px);
  border-left: 1px solid rgba(255, 255, 255, 0.12);
  z-index: 15;
  display: flex;
  flex-direction: column;
  padding: 14px;
  cursor: default;
}

.fs-drawer-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 14px;
  font-weight: 600;
  color: #fff;
  padding-bottom: 10px;
  margin-bottom: 10px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.1);
}

.fs-ep-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 8px;
  overflow-y: auto;
}

.fs-ep-btn {
  height: 38px;
  border-radius: 6px;
  background: rgba(255, 255, 255, 0.08);
  color: rgba(255, 255, 255, 0.9);
  font-size: 13px;
  font-weight: 500;
}

.fs-ep-btn:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.18);
}

.fs-ep-btn.active {
  background: var(--accent);
  color: #fff;
  font-weight: 600;
}

.fs-ep-btn.disabled {
  opacity: 0.35;
  cursor: not-allowed;
}

@media (max-width: 640px) {
  .hide-xs {
    display: none;
  }
  .stage-shell:not(.fullscreen) .hide-xs-inline {
    display: none;
  }
  .hud-bottom {
    padding: 14px 10px 8px;
  }
  .hud-top {
    padding: 10px 10px 20px;
  }
  .hud-left,
  .hud-right {
    gap: 2px;
  }
  .hud-btn {
    min-width: 28px;
    height: 30px;
    padding: 0 4px;
  }
  .hud-select {
    height: 26px;
    padding: 0 4px;
    font-size: 11px;
  }
  .time-text {
    font-size: 11px;
    margin-left: 2px;
  }
}
</style>
