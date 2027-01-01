<script setup lang="ts">
import { ref, computed, watch, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  api,
  type Series,
  type Episode,
  type PlaybackInfo,
  type StreamOption,
  type Album,
  type SeriesSummary,
  streamPlayable,
  streamNeedsFFmpeg,
  type RemuxRoute,
} from '@/api/client'
import { libraryStore } from '@/stores/history'
import { prefsStore, type PlaybackMode } from '@/stores/prefs'
import { runtimeStore } from '@/stores/runtime'
import SeamlessPlayer from '@/components/SeamlessPlayer.vue'
import type { PlayerMode } from '@/media/playerSession'
import { canAttemptDualGlobalTs } from '@/media/vffmse/dual_buf_global_ts/player'
import { canAttemptVffgo } from '@/media/direct/vffgo/player'
import CommentPanel, { type CommentSub } from '@/components/CommentPanel.vue'
import DanmakuPanel from '@/components/DanmakuPanel.vue'
import SeasonBlock from '@/components/SeasonBlock.vue'
import AdaptBlock from '@/components/AdaptBlock.vue'
import SeriesHeader from '@/components/SeriesHeader.vue'
import SideRecs from '@/components/SideRecs.vue'
import EpisodePanel from '@/components/EpisodePanel.vue'
import PanelTabs, { type PanelKey } from '@/components/PanelTabs.vue'
import ControlBar, { type DownloadState } from '@/components/ControlBar.vue'
import { useDanmaku } from '@/composables/useDanmaku'

const route = useRoute()
const router = useRouter()

const seriesId = computed(() => String(route.params.id || ''))
const series = ref<Series | null>(null)
const episodes = ref<Episode[]>([])
const seasons = ref<Album | null>(null)
const recommends = ref<SeriesSummary[]>([])
const adaptations = ref<SeriesSummary[]>([])

const detailLoading = ref(false)
const detailError = ref('')

const currentEpisode = ref<Episode | null>(null)
const playback = ref<PlaybackInfo | null>(null)
const selectedToken = ref('')
const playLoading = ref(false)
const playError = ref('')

// Preloaded next episode playback state for seamless zero-wait handover
const nextPlayback = ref<PlaybackInfo | null>(null)
const nextEpisodeForPreload = ref<Episode | null>(null)

const currentSec = ref(0)
const activePanel = ref<'episodes' | 'danmaku' | 'comments'>('episodes')

// 评论子 tab 选中态留宿主：CommentPanel 会随主 tab v-if 卸载重挂，状态需跨挂载保持；切集不复位，换剧回本集评论。
const commentSub = ref<CommentSub>('episode')

// 评论面板：列表 / 回复线程状态已下沉到 CommentPanel；宿主顶部 tab 只保留本集计数回填。
const episodeTotal = ref(0)
const episodeLoadedLen = ref(0)
function onCommentCounts(p: { episodeTotal: number; episodeLoadedLen: number }) {
  episodeTotal.value = p.episodeTotal
  episodeLoadedLen.value = p.episodeLoadedLen
}
const autoNext = computed({
  get: () => prefsStore.autoNext,
  set: (v: boolean) => {
    prefsStore.autoNext = v
  },
})
const playbackRate = computed({
  get: () => prefsStore.playbackRate,
  set: (v: number) => {
    prefsStore.playbackRate = v
  },
})
const resumeSeconds = ref(0)
// 整集重载（切路线 / 清晰度 / 播放模式）前是否暂停：装载新会话时保持暂停；切集时重置。
const resumePaused = ref(false)

const playerRef = ref<InstanceType<typeof SeamlessPlayer> | null>(null)

// 弹幕 controller：浮动字幕层与右侧弹幕面板共享的单一数据源。
const dm = useDanmaku({
  getEpisode: () => currentEpisode.value,
  getSeriesId: () => seriesId.value,
  currentSec,
  seekTo: (sec) => playerRef.value?.seekTo?.(sec),
})
// 响应式字段解构到顶层绑定，模板才能自动解包；方法仍走 dm。
const dmList = dm.list
const dmTotal = dm.total
const dmLoading = dm.loading
const dmError = dm.error
const dmHasMore = dm.hasMore
const dmEnabled = dm.enabled

const currentIndex = computed(() => {
  if (!currentEpisode.value) return -1
  return episodes.value.findIndex((e) => e.id === currentEpisode.value!.id)
})

const hasPrev = computed(() => currentIndex.value > 0)
const hasNext = computed(() => currentIndex.value >= 0 && currentIndex.value < episodes.value.length - 1)

const nextEpisode = computed<Episode | null>(() => {
  if (!hasNext.value) return null
  return episodes.value[currentIndex.value + 1] || null
})

function pickMatchingStream(info: PlaybackInfo | null): StreamOption | null {
  if (!info?.streams?.length) return null
  const playable = info.streams.filter(streamPlayable)
  const pool = playable.length ? playable : info.streams
  if (prefsStore.preferredDefinition) {
    const matched = pool.find((s) => s.definition === prefsStore.preferredDefinition)
    if (matched) return matched
  }
  return pool.find((s) => s.token === info.default_token) || pool[0]
}

const activeStream = computed<StreamOption | null>(() => {
  if (!playback.value?.streams?.length) return null
  return (
    playback.value.streams.find((s) => s.token === selectedToken.value) ||
    playback.value.streams[0]
  )
})

const nextStream = computed<StreamOption | null>(() => {
  if (!nextPlayback.value || !nextEpisode.value) return null
  if (nextPlayback.value.episode_id !== nextEpisode.value.id) return null
  return pickMatchingStream(nextPlayback.value)
})

const isVerticalVideo = computed(() => {
  const s = activeStream.value
  if (s?.width && s?.height) return s.height > s.width
  return currentEpisode.value?.vertical ?? true
})

const downloadHref = computed(() => {
  if (!activeStream.value || !series.value || !currentEpisode.value) return ''
  const name = `${series.value.title}_第${currentEpisode.value.number}集_${activeStream.value.definition}.mp4`
  return `${activeStream.value.download_url}&name=${encodeURIComponent(name)}`
})

// ffmpeg 是否可用；未知状态（null）不锁死
const ffmpegOk = computed(() => runtimeStore.value.ffmpegAvailable !== false)
// 当前流是否必须依赖 ffmpeg（加密带 key / 音视频分离）；明文片为 false
const currentNeedsFFmpeg = computed(() => streamNeedsFFmpeg(activeStream.value))
// 可走 vmp4 后端写盘下载的流（不依赖服务端 ffmpeg）
const canDownloadVMP4 = computed(() => !!activeStream.value?.vmp4_url)
// 当前流同时具备 vff / vmp4 两条 remux 直喂路线时，才显示路线切换入口。
const canSwitchRemux = computed(
  () => !!activeStream.value?.vff_url && !!activeStream.value?.vmp4_url,
)
// vffmse 分段 MSE 路线（后端 libavformat demux + mpv 决策层）：独立第三条平级路线。
const canVffMse = computed(() => !!activeStream.value?.vffmse_url)
// 纯 TS 本地组片双 SB 全局轴：资格基于直连上游 URL，不依赖 vffmse_url 后端会话。
const canVffMseTs = computed(() => canAttemptDualGlobalTs(activeStream.value as StreamOption | null))
// vffgo 纯 Go 无状态直喂：资格基于直喂口径 + vffgo_url。
const canVffgo = computed(
  () => !!activeStream.value && canAttemptVffgo(activeStream.value),
)
// vffmse 系 MSE 通路：单 sb / 双 sb / 单 sb 全局轴 / 双 sb 全局轴（ffmpeg / pure-go / pure-ts）。
const VFFMSE_MODES: PlaybackMode[] = ['vffmse', 'vffmse-dual', 'vffmse-global', 'vffmse-dual-global', 'vffmse-dual-global-go', 'vffmse-dual-global-ts']
const isVffMseMode = (m: string): boolean => VFFMSE_MODES.includes(m as PlaybackMode)
/** 播放模式归一到后端路线族：vffgo / vmp4 / vff / vffmse；无活跃会话返回 null。 */
function routeFamily(mode: PlaybackMode | null): string | null {
  if (!mode) return null
  if (mode === 'vffgo') return 'vffgo'
  if (mode === 'vmp4') return 'vmp4'
  if (mode === 'vff') return 'vff'
  if (isVffMseMode(mode)) return 'vffmse'
  return null
}
/** 统一下拉取值：MSE/代理引擎模式（PlaybackMode）或后端直喂路线（RemuxRoute）。 */
type RouteChoice = PlaybackMode
// 任意一条可切换路线具备时显示统一路线下拉。
const canSwitchRoute = computed(() => canSwitchRemux.value || canVffMse.value || canVffMseTs.value || canVffgo.value)
// 统一下拉当前值：选中 vffmse 系 MSE 模式且该模式资格具备时取对应模式，否则取直喂 remux 偏好。
const activeRoute = computed<RouteChoice>(() => {
  if (prefsStore.playbackMode === 'vffgo') return canVffgo.value ? 'vffgo' : prefsStore.remuxRoute
  if (!isVffMseMode(prefsStore.playbackMode)) return prefsStore.remuxRoute
  if (prefsStore.playbackMode === 'vffmse-dual-global-ts') {
    return canVffMseTs.value ? prefsStore.playbackMode : prefsStore.remuxRoute
  }
  return canVffMse.value ? prefsStore.playbackMode : prefsStore.remuxRoute
})

/** 加密流解密位置标签：pure-TS 通路在浏览器内本地解密，其余路线由后端流式解密。 */
const drmLabel = computed(() =>
  activeRoute.value === 'vffmse-dual-global-ts' ? '前端本地解密' : '服务端流式解密',
)

// 切到 MSE 路线（vffmse 系四条通路）：走 MSE 引擎热切换（switchEngine），不重建直喂连接。
function switchToMse(route: PlaybackMode) {
  if (prefsStore.playbackMode === route) return
  prefsStore.playbackMode = route
  if (playerRef.value && activeStream.value) {
    playerRef.value.switchEngine(route as PlayerMode)
    return
  }
  if (currentEpisode.value) {
    resumeSeconds.value = playerRef.value?.getCurrentTime() || 0
    resumePaused.value = playerRef.value?.isPaused() ?? false
    selectEpisode(currentEpisode.value, true)
  }
}

// 统一路线切换：vff/vmp4 走直喂重载链路，vffmse 系四条通路走 MSE 引擎热切换。
function switchRoute(route: RouteChoice) {
  // 跨族切换：旧路线后端资源随模式生命周期回收；同族、MSE 族内互切不触发。
  const oldFamily = routeFamily(playerRef.value?.currentMode() ?? null)
  const newFamily = routeFamily(route as PlaybackMode)
  if (oldFamily && newFamily && oldFamily !== newFamily) {
    void api.resetRoute(oldFamily).catch(() => {})
  }
  if (isVffMseMode(route as PlaybackMode)) {
    switchToMse(route as PlaybackMode)
    return
  }
  // vffgo 纯 Go 直喂：写入 playbackMode 偏好后重建当前集，保留播放位置。
  if (route === 'vffgo') {
    if (prefsStore.playbackMode === 'vffgo') return
    prefsStore.playbackMode = 'vffgo'
    if (currentEpisode.value) {
      const pausedNow = playerRef.value?.isPaused() ?? false
      resumeSeconds.value = playerRef.value?.getCurrentTime() || 0
      resumePaused.value = pausedNow
      selectEpisode(currentEpisode.value, true)
    }
    return
  }
  // 从 MSE / vffgo 切回直喂时复位为直喂路线偏好，避免工厂优先选 MSE / vffgo 压制直喂。
  if (isVffMseMode(prefsStore.playbackMode) || prefsStore.playbackMode === 'vffgo') {
    prefsStore.playbackMode = route as RemuxRoute
  }
  switchRemuxRoute(route as RemuxRoute)
}

// 切换 remux 路线（vff ffmpeg 库 / vmp4 纯 Go）：写入偏好后重建当前集，保留播放位置。
function switchRemuxRoute(route: RemuxRoute) {
  // 当前实际会话：vffmse 系为 MSE 引擎、vffgo 为纯 Go 直喂会话，普通 remux 直喂下 currentMode 为 null。
  const curMode = playerRef.value?.currentMode() ?? null
  const onMse = curMode !== null && isVffMseMode(curMode)
  const onVffgo = curMode === 'vffgo'
  // 仅当「当前已是同一直喂路线」才跳过；从 MSE / vffgo 切来即便 remuxRoute 偏好值
  // 相同（默认 vmp4）也要强制重建直喂，否则旧 MSE blob / vffgo 媒体源不会被拆除。
  const alreadyOnRoute = !onMse && !onVffgo && prefsStore.remuxRoute === route
  if (alreadyOnRoute) return
  prefsStore.remuxRoute = route
  if (currentEpisode.value) {
    const pausedNow = playerRef.value?.isPaused() ?? false
    resumeSeconds.value = playerRef.value?.getCurrentTime() || 0
    resumePaused.value = pausedNow
    selectEpisode(currentEpisode.value, true)
  }
}
// 播放失败重解析（自动重试 / 手动按钮共用）：先记位置与暂停快照，再强制回上游拿新地址。
// 暂停中出错则重试完仍暂停，播放中出错则续播；对齐 MyDouyin 保留位置重走 play。
function onPlayerRetry() {
  if (!currentEpisode.value) return
  resumeSeconds.value = playerRef.value?.getCurrentTime() || 0
  resumePaused.value = playerRef.value?.isPaused() ?? false
  selectEpisode(currentEpisode.value, true)
}

// 下载按钮禁用：vmp4 流不看 ffmpeg；旧链路流在 ffmpeg 不可用且需要时禁用
const downloadDisabled = computed(() => !canDownloadVMP4.value && !ffmpegOk.value && currentNeedsFFmpeg.value)

const downloading = ref(false)

// 清晰度下拉：宿主归并可播态与副标题，ControlBar 只做受控展示。
const qualityOptions = computed(() =>
  (playback.value?.streams || []).map((s) => {
    const playable = streamPlayable(s)
    const codecPart = s.codec ? ` · ${s.codec === 'bytevc1' ? 'HEVC' : s.codec}` : ''
    return {
      token: s.token,
      label: `${s.definition} ${playable ? codecPart : ' · 暂不可播'}`,
      playable,
    }
  }),
)

// 解码路线下拉：宿主按资格归并可选项，ControlBar 只 v-for。
const routeOptions = computed<{ value: PlaybackMode; label: string }[]>(() => {
  const s = activeStream.value
  const list: { value: PlaybackMode; label: string }[] = []
  if (s?.vmp4_url) list.push({ value: 'vmp4', label: '后端・流式解密・pure-golang' })
  if (canVffgo.value) list.push({ value: 'vffgo', label: '后端・流式解密・pure-golang (vffgo)' })
  if (s?.vff_url) list.push({ value: 'vff', label: '后端・流式解密・ffmpeg' })
  if (canVffMseTs.value) {
    list.push({ value: 'vffmse-dual-global-ts', label: '前端・MSE・双 SB・全局轴 + 前端・本地解密・pure-TS' })
  }
  if (s?.vffmse_url) {
    list.push({ value: 'vffmse-dual-global-go', label: '前端・MSE・双 SB・全局轴 + 后端・流式解密・pure-golang' })
    list.push({ value: 'vffmse-dual-global', label: '前端・MSE・双 SB・全局轴 + 后端・流式解密・ffmpeg' })
    list.push({ value: 'vffmse-global', label: '前端・MSE・单 SB・全局轴 + 后端・流式解密・ffmpeg' })
    list.push({ value: 'vffmse-dual', label: '前端・MSE・双 SB + 后端・流式解密・ffmpeg' })
    list.push({ value: 'vffmse', label: '前端・MSE・单 SB + 后端・流式解密・ffmpeg' })
  }
  return list
})

// 下载三态：宿主归并成受控状态，ControlBar 按 kind 渲染。
const downloadState = computed<DownloadState>(() => {
  if (canDownloadVMP4.value) {
    return {
      kind: 'vmp4',
      href: '',
      downloading: downloading.value,
      title: '下载当前分集（后端解密后保存到本机 Downloads）',
    }
  }
  if (downloadHref.value && !downloadDisabled.value) {
    return {
      kind: 'link',
      href: downloadHref.value,
      downloading: false,
      title: '下载当前分集（已自动解密为明文 MP4）',
    }
  }
  if (downloadHref.value) {
    return {
      kind: 'disabled',
      href: '',
      downloading: false,
      title: '该分集需 ffmpeg 解密/合并，服务端未安装 ffmpeg，暂不支持下载',
    }
  }
  return { kind: 'none', href: '', downloading: false, title: '' }
})

const toastText = ref('')
let toastTimer: ReturnType<typeof setTimeout> | null = null

function showToast(text: string, ms = 2000) {
  toastText.value = text
  if (toastTimer) clearTimeout(toastTimer)
  toastTimer = setTimeout(() => {
    toastText.value = ''
    toastTimer = null
  }, ms)
}

async function doDownload() {
  const s = activeStream.value
  if (!s || !series.value || !currentEpisode.value || downloading.value) return
  downloading.value = true
  try {
    const res = await api.downloadEpisode(s.token, {
      title: series.value.title,
      seriesId: series.value.id,
      ep: String(currentEpisode.value.number),
      episode: currentEpisode.value.id,
    })
    showToast(res.path ? `已保存：${res.path}` : '下载完成')
  } catch (e) {
    showToast(e instanceof Error ? e.message : '下载失败')
  } finally {
    downloading.value = false
  }
}

let lastSavedAt = 0

async function loadSeries(id: string) {
  if (!id) return
  detailLoading.value = true
  detailError.value = ''
  series.value = null
  episodes.value = []
  seasons.value = null
  recommends.value = []
  adaptations.value = []
  currentEpisode.value = null
  playback.value = null
  nextPlayback.value = null
  nextEpisodeForPreload.value = null
  dm.reset()
  commentSub.value = 'episode'
  episodeTotal.value = 0
  episodeLoadedLen.value = 0

  try {
    const data = await api.seriesDetail(id)
    series.value = data.series
    episodes.value = data.episodes || []

    const queryEp = Number(route.query.ep)
    const saved = libraryStore.getWatchProgress(id)
    let target: Episode | undefined
    if (queryEp > 0) {
      target = episodes.value.find((e) => e.number === queryEp)
    } else if (saved) {
      target = episodes.value.find((e) => e.id === saved.episodeId || e.number === saved.episodeNumber)
    }
    // 记忆进度仅当属于本次目标集时恢复；queryEp 直接定位到某集时同样套用，避免重进从头播。
    if (target && saved && (saved.episodeId === target.id || saved.episodeNumber === target.number)) {
      const dur = saved.duration || target.duration_seconds || 0
      if (saved.position > 3 && (dur <= 0 || saved.position < dur - 5)) {
        resumeSeconds.value = saved.position
      } else {
        resumeSeconds.value = 0
      }
    }
    if (!target && episodes.value.length) {
      target = episodes.value[0]
    }
    if (target) {
      await selectEpisode(target, false)
    }

    // G2a: seasons 先发起，作为 G3 闸门；失败不阻塞后续。
    const seasonsP = api
      .seasons(id)
      .then((res) => {
        if (seriesId.value === id && (res.seasons?.length || 0) > 1) {
          seasons.value = res
        }
      })
      .catch(() => {})

    await Promise.allSettled([seasonsP])

    // G3: recommend / adaptations 重聚合，等 G2a 完成后再并发发起。
    api
      .recommend(id)
      .then((res) => {
        if (seriesId.value === id) {
          recommends.value = (res.items || []).filter((it) => it.id !== id).slice(0, 12)
        }
      })
      .catch(() => {})

    api
      .adaptations(id)
      .then((res) => {
        if (seriesId.value === id) {
          adaptations.value = res.items || []
        }
      })
      .catch(() => {})
  } catch (e: any) {
    detailError.value = e?.message || '短剧详情加载失败'
  } finally {
    detailLoading.value = false
  }
}

function onPickEpisode(ep: Episode) {
  resumeSeconds.value = 0
  selectEpisode(ep)
}

async function selectEpisode(ep: Episode, refresh = false) {
  const preloaded = !refresh && nextPlayback.value?.episode_id === ep.id ? nextPlayback.value : null

  // 切集（refresh=false）自动播放；同集重载（切路线 / 模式，refresh=true）保留切换前暂停状态。
  if (!refresh) resumePaused.value = false

  currentEpisode.value = ep

  playError.value = ''
  dm.reset()
  episodeTotal.value = 0
  episodeLoadedLen.value = 0
  nextPlayback.value = null
  nextEpisodeForPreload.value = null

  if (route.query.ep !== String(ep.number)) {
    router.replace({ query: { ...route.query, ep: String(ep.number) } }).catch(() => {})
  }

  if (series.value) {
    libraryStore.recordWatch({
      seriesId: series.value.id,
      title: series.value.title,
      coverUrl: series.value.cover_url,
      episodeId: ep.id,
      episodeNumber: ep.number,
      totalEpisodes: series.value.episode_count || episodes.value.length,
      position: resumeSeconds.value,
      duration: ep.duration_seconds,
    })
  }

  currentSec.value = 0
  // 弹幕：play 就绪后再拉（浮动字幕尽早出来）；开关开或面板停在弹幕 tab 才取，关闭态留到切 tab 补拉。
  const maybeLoadDanmaku = () => {
    if (dmEnabled.value || activePanel.value === 'danmaku') dm.load()
  }

  // Seamless path: reuse already-resolved & pre-buffered playback info immediately!
  if (preloaded) {
    playLoading.value = false
    playback.value = preloaded
    const chosen = pickMatchingStream(preloaded)
    selectedToken.value = chosen?.token || preloaded.default_token || preloaded.streams[0]?.token || ''
    maybeLoadDanmaku()
    return
  }

  playLoading.value = true
  playback.value = null
  selectedToken.value = ''

  try {
    const info = await api.resolvePlayback(ep.id, seriesId.value, refresh)
    if (currentEpisode.value?.id !== ep.id) return
    playback.value = info
    const chosen = pickMatchingStream(info)
    selectedToken.value = chosen?.token || info.default_token || info.streams[0]?.token || ''
    maybeLoadDanmaku()
  } catch (e: any) {
    if (currentEpisode.value?.id !== ep.id) return
    playError.value = e?.message || '播放地址解析失败'
  } finally {
    if (currentEpisode.value?.id === ep.id) {
      playLoading.value = false
    }
  }
}

async function handlePreloadNext() {
  const nxt = nextEpisode.value
  if (!nxt || !nxt.playable) return
  if (nextPlayback.value?.episode_id === nxt.id) return
  nextEpisodeForPreload.value = nxt
  try {
    const info = await api.resolvePlayback(nxt.id, seriesId.value)
    if (nextEpisode.value?.id === nxt.id) {
      nextPlayback.value = info
    }
  } catch {
    // Non-critical preload failure
  }
}

function switchQuality(token: string) {
  if (token === selectedToken.value) return
  const st = playback.value?.streams.find((s) => s.token === token)
  if (st && !streamPlayable(st)) {
    playError.value = '该清晰度为私有编码，暂不支持播放，请选择其他清晰度'
    return
  }
  if (st?.definition) {
    prefsStore.preferredDefinition = st.definition
  }
  resumeSeconds.value = playerRef.value?.getCurrentTime() || 0
  resumePaused.value = playerRef.value?.isPaused() ?? false
  selectedToken.value = token
}

function goPrev() {
  if (hasPrev.value) {
    resumeSeconds.value = 0
    selectEpisode(episodes.value[currentIndex.value - 1])
  }
}

function goNext() {
  if (hasNext.value) {
    resumeSeconds.value = 0
    selectEpisode(episodes.value[currentIndex.value + 1])
  }
}

function onPlayerTimeUpdate(sec: number, dur: number) {
  currentSec.value = sec
  const now = Date.now()
  if (now - lastSavedAt > 4000 && series.value && currentEpisode.value) {
    lastSavedAt = now
    libraryStore.recordWatch({
      seriesId: series.value.id,
      title: series.value.title,
      coverUrl: series.value.cover_url,
      episodeId: currentEpisode.value.id,
      episodeNumber: currentEpisode.value.number,
      totalEpisodes: series.value.episode_count || episodes.value.length,
      position: Math.floor(sec),
      duration: Math.floor(dur || currentEpisode.value.duration_seconds || 0),
    })
  }
}

function onSelectPanel(panel: PanelKey) {
  activePanel.value = panel
  if (panel === 'danmaku') dm.load()
}

watch(
  seriesId,
  (id) => {
    resumeSeconds.value = 0
    loadSeries(id)
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  if (toastTimer) clearTimeout(toastTimer)
  if (series.value && currentEpisode.value) {
    const pos = Math.floor(playerRef.value?.getCurrentTime() || 0)
    libraryStore.recordWatch({
      seriesId: series.value.id,
      title: series.value.title,
      coverUrl: series.value.cover_url,
      episodeId: currentEpisode.value.id,
      episodeNumber: currentEpisode.value.number,
      totalEpisodes: series.value.episode_count || episodes.value.length,
      position: pos,
      duration: currentEpisode.value.duration_seconds || 0,
    })
  }
})
</script>

<template>
  <div class="container page">
    <div v-if="detailLoading" class="state-box">正在加载剧集与分集列表…</div>
    <div v-else-if="detailError" class="state-box">
      <p>{{ detailError }}</p>
      <button class="btn btn-primary" @click="loadSeries(seriesId)">重试</button>
    </div>

    <template v-else-if="series">
      <div class="watch-layout">
        <!-- Left: Seamless Dual-Slot Video Theater -->
        <div class="player-column">
          <SeamlessPlayer
            ref="playerRef"
            :series-title="series.title"
            :episodes="episodes"
            :current-episode="currentEpisode"
            :active-stream="activeStream"
            :streams="playback?.streams || []"
            :selected-token="selectedToken"
            :next-episode="nextEpisode"
            :next-stream="nextStream"
            :danmaku-list="dmList"
            :danmaku-enabled="dmEnabled"
            :auto-next="autoNext"
            :playback-rate="playbackRate"
            :is-vertical="isVerticalVideo"
            :play-loading="playLoading"
            :play-error="playError"
            :resume-seconds="resumeSeconds"
            :resume-paused="resumePaused"
            :duration-hint="playback?.duration_seconds || currentEpisode?.duration_seconds || 0"
            @prev="goPrev"
            @next="goNext"
            @select-episode="(ep) => { resumeSeconds = 0; selectEpisode(ep) }"
            @switch-quality="switchQuality"
            @update:danmaku-enabled="dm.setEnabled"
            @update:auto-next="(v) => (autoNext = v)"
            @update:playback-rate="(v) => (playbackRate = v)"
            @retry="onPlayerRetry"
            @time-update="onPlayerTimeUpdate"
            @request-preload-next="handlePreloadNext"
          />

          <!-- Controls Toolbar under Video -->
          <ControlBar
            :has-prev="hasPrev"
            :has-next="hasNext"
            :danmaku-enabled="dmEnabled"
            :danmaku-count="dmList.length"
            :quality-options="qualityOptions"
            :selected-token="selectedToken"
            v-model:playback-rate="playbackRate"
            :download-state="downloadState"
            :can-retry="!!currentEpisode"
            :show-route="canSwitchRoute"
            :active-route="activeRoute"
            :route-options="routeOptions"
            @prev="goPrev"
            @next="goNext"
            @toggle-danmaku="dm.toggle()"
            @select-quality="switchQuality"
            @download="doDownload"
            @retry="onPlayerRetry"
            @select-route="switchRoute"
          />

          <!-- Series Info Card -->
          <section class="info-card">
            <SeriesHeader
              :series="series"
              :episode-number="currentEpisode?.number || null"
              :episode-count="episodes.length"
              :is-protected="!!activeStream?.protected"
              :drm-label="drmLabel"
            />

            <SeasonBlock :seasons="seasons" :current-series-id="seriesId" />

            <AdaptBlock :adaptations="adaptations" />
          </section>
        </div>

        <!-- Right: Episode Selector Panel -->
        <aside class="episodes-panel">
          <PanelTabs
            :active="activePanel"
            :danmaku-count="dmTotal || dmList.length"
            :comment-count="episodeTotal || episodeLoadedLen"
            @select="onSelectPanel"
          />

          <div v-if="activePanel === 'episodes'">
            <EpisodePanel
              :episodes="episodes"
              :current-episode="currentEpisode"
              v-model:auto-next="autoNext"
              :recommends="recommends"
              @pick="onPickEpisode"
            />
          </div>

          <DanmakuPanel
            v-if="activePanel === 'danmaku'"
            :list="dmList"
            :total="dmTotal"
            :loading="dmLoading"
            :error="dmError"
            :has-more="dmHasMore"
            :enabled="dmEnabled"
            :current-sec="currentSec"
            @toggle="dm.toggle()"
            @seek="dm.seek"
            @reload="dm.reload"
          />

          <CommentPanel
            v-if="activePanel === 'comments'"
            :series-id="seriesId"
            :episode-id="currentEpisode?.id || ''"
            v-model:comment-sub="commentSub"
            @counts="onCommentCounts"
          />
        </aside>
      </div>
    </template>

    <div v-if="toastText" class="toast-pill">{{ toastText }}</div>
  </div>
</template>

<style scoped>
.watch-layout {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 340px;
  gap: 20px;
  align-items: start;
}

@media (max-width: 1024px) {
  .watch-layout {
    grid-template-columns: 1fr;
  }
}

.player-column {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-width: 0;
}

.toast-pill {
  position: fixed;
  bottom: 48px;
  left: 50%;
  transform: translateX(-50%);
  padding: 8px 16px;
  border-radius: 999px;
  background: rgba(12, 13, 16, 0.85);
  border: 1px solid rgba(255, 255, 255, 0.14);
  color: #fff;
  font-size: 13px;
  font-weight: 500;
  z-index: 100;
  pointer-events: none;
  max-width: 80vw;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.info-card {
  padding: 18px 20px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
}

.episodes-panel {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  padding: 16px;
  display: flex;
  flex-direction: column;
}

</style>
