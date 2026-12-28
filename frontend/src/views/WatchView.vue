<script setup lang="ts">
import { ref, computed, watch, nextTick, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  api,
  formatCount,
  formatDuration,
  formatAgo,
  formatDateLabel,
  proxyImg,
  type Series,
  type Episode,
  type PlaybackInfo,
  type StreamOption,
  type Album,
  type Season,
  type SeriesSummary,
  type Danmaku,
  type Comment,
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
import CoverImage from '@/components/CoverImage.vue'
import { splitSpans, type DmSpan } from '@/components/danmaku/emoji'
import { useInfiniteScroll } from '@/composables/useInfiniteScroll'
import {
  Bookmark,
  BookmarkCheck,
  SkipBack,
  SkipForward,
  Download,
  RefreshCw,
  MessageSquareText,
  Lock,
  Flame,
  Eye,
} from 'lucide-vue-next'

const route = useRoute()
const router = useRouter()

const seriesId = computed(() => String(route.params.id || ''))
const series = ref<Series | null>(null)
const episodes = ref<Episode[]>([])
const seasons = ref<Album | null>(null)
const recommends = ref<SeriesSummary[]>([])
const adaptations = ref<SeriesSummary[]>([])
const adaptationsLoading = ref(false)
const collapsedAdapt = ref<Record<string, boolean>>({})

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
  for (const a of adaptations.value) {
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

// 全系列季栏目品类：取首个带品类的季（同一部剧各季品类一致）。
const seasonsFormat = computed<string | null>(() => {
  const first = seasons.value?.seasons?.find(s => s.format)
  return first?.format || null
})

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

function isCurrentSeason(s: Season) {
  return s.series_id === seriesId.value
}
function isSeasonOnline(s: Season) {
  return !!s.episode_count
}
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

const danmakuList = ref<Danmaku[]>([])
const danmakuTotal = ref(0)
const danmakuLoading = ref(false)
const danmakuLoaded = ref(false)
const currentSec = ref(0)
const activePanel = ref<'episodes' | 'danmaku' | 'comments'>('episodes')

// 评论面板：本集评论 / 剧评两个子 tab，回复线程按需展开。
const commentSub = ref<'episode' | 'series'>('episode')
const commentList = ref<Comment[]>([])
const episodeTotal = ref(0)
const seriesTotal = ref(0)
const episodeLoadedLen = ref(0)
const seriesLoadedLen = ref(0)
const commentCursor = ref('')
const commentHasMore = ref(false)
const commentLoading = ref(false)
const commentError = ref('')
const commentSentinel = ref<HTMLElement | null>(null)
const commentScore = ref('')
const commentScoreCount = ref(0)
const replyMap = ref<Record<string, Comment[]>>({})
const replyLoading = ref<Record<string, boolean>>({})
const replyExpanded = ref<Record<string, boolean>>({})
const danmakuEnabled = computed({
  get: () => prefsStore.danmakuEnabled,
  set: (v: boolean) => {
    prefsStore.danmakuEnabled = v
    const ep = currentEpisode.value
    if (v && ep && !danmakuLoaded.value && !danmakuLoading.value) loadDanmaku(ep)
  },
})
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

// Episode chunking for long series (e.g. 1-30, 31-60, 61-90)
const CHUNK_SIZE = 30
const activeChunk = ref(0)

const episodeChunks = computed(() => {
  const total = episodes.value.length
  const chunks: { label: string; start: number; end: number }[] = []
  for (let i = 0; i < total; i += CHUNK_SIZE) {
    const start = i
    const end = Math.min(i + CHUNK_SIZE, total)
    chunks.push({
      label: `${episodes.value[start].number}-${episodes.value[end - 1].number}`,
      start,
      end,
    })
  }
  return chunks
})

const visibleEpisodes = computed(() => {
  const ch = episodeChunks.value[activeChunk.value]
  if (!ch) return episodes.value
  return episodes.value.slice(ch.start, ch.end)
})

// 选集面板 DOM 容器：分组条与集数网格同处一个纵向滚动流，切换后把激活项滚入可视区。
const panelRef = ref<HTMLElement | null>(null)

watch(activeChunk, () => {
  void nextTick(() => {
    panelRef.value?.querySelector('.chunk-tab.active')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })
})

watch(currentEpisode, () => {
  void nextTick(() => {
    panelRef.value?.querySelector('.ep-btn.active')?.scrollIntoView({ block: 'nearest' })
  })
})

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

const isFav = computed(() => (series.value ? libraryStore.isFavorite(series.value.id) : false))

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
// vffgo 独立端口直喂：HTTP vffgoOpenSession(stream.token) 建会话，资格基于直喂口径 + 流上 token。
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
  // vffgo 独立端口直喂：写入 playbackMode 偏好后重建当前集，保留播放位置。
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
  // 当前实际会话：vffmse 系为 MSE 引擎、vffgo 为独立端口直喂会话，普通 remux 直喂下 currentMode 为 null。
  const curMode = playerRef.value?.currentMode() ?? null
  const onMse = curMode !== null && isVffMseMode(curMode)
  const onVffgo = curMode === 'vffgo'
  // 仅当「当前已是同一直喂路线」才跳过；从 MSE / vffgo 切来即便 remuxRoute 偏好值
  // 相同（默认 vmp4）也要强制重建直喂，否则旧 MSE blob / vffgo listener 会话不会被拆除。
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
// 下载按钮禁用：vmp4 流不看 ffmpeg；旧链路流在 ffmpeg 不可用且需要时禁用
const downloadDisabled = computed(() => !canDownloadVMP4.value && !ffmpegOk.value && currentNeedsFFmpeg.value)

const downloading = ref(false)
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
  collapsedAdapt.value = {}
  currentEpisode.value = null
  playback.value = null
  nextPlayback.value = null
  nextEpisodeForPreload.value = null
  danmakuList.value = []
  danmakuTotal.value = 0
  danmakuLoaded.value = false
  danmakuLoading.value = false
  resetComments()
  episodeTotal.value = 0
  seriesTotal.value = 0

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

    api
      .seasons(id)
      .then((res) => {
        if (seriesId.value === id && (res.seasons?.length || 0) > 1) {
          seasons.value = res
        }
      })
      .catch(() => {})

    api
      .recommend(id)
      .then((res) => {
        if (seriesId.value === id) {
          recommends.value = (res.items || []).filter((it) => it.id !== id).slice(0, 12)
        }
      })
      .catch(() => {})

    adaptationsLoading.value = true
    api
      .adaptations(id)
      .then((res) => {
        if (seriesId.value === id) {
          adaptations.value = res.items || []
        }
      })
      .catch(() => {})
      .finally(() => {
        if (seriesId.value === id) adaptationsLoading.value = false
      })
  } catch (e: any) {
    detailError.value = e?.message || '短剧详情加载失败'
  } finally {
    detailLoading.value = false
  }
}

async function selectEpisode(ep: Episode, refresh = false) {
  const preloaded = !refresh && nextPlayback.value?.episode_id === ep.id ? nextPlayback.value : null

  // 切集（refresh=false）自动播放；同集重载（切路线 / 模式，refresh=true）保留切换前暂停状态。
  if (!refresh) resumePaused.value = false

  currentEpisode.value = ep
  const idx = episodes.value.findIndex((x) => x.id === ep.id)
  if (idx >= 0) {
    activeChunk.value = Math.floor(idx / CHUNK_SIZE)
  }

  playError.value = ''
  danmakuList.value = []
  danmakuTotal.value = 0
  danmakuLoaded.value = false
  danmakuLoading.value = false
  resetComments()
  episodeTotal.value = 0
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

  // 弹幕：仅在屏幕弹幕开启、或面板正停在弹幕 tab 时后台预取；关闭态留到切进弹幕 tab 再补拉。
  currentSec.value = 0
  if (danmakuEnabled.value || activePanel.value === 'danmaku') {
    loadDanmaku(ep)
  }

  const sid = seriesId.value
  api.episodeComments(sid, ep.id, '')
    .then((res) => {
      if (currentEpisode.value?.id === ep.id) episodeTotal.value = res.total || 0
    })
    .catch(() => {})

  if (activePanel.value === 'comments' && commentSub.value === 'episode') {
    loadComments(true)
  }

  // Seamless path: reuse already-resolved & pre-buffered playback info immediately!
  if (preloaded) {
    playLoading.value = false
    playback.value = preloaded
    const chosen = pickMatchingStream(preloaded)
    selectedToken.value = chosen?.token || preloaded.default_token || preloaded.streams[0]?.token || ''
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

function toggleFavorite() {
  if (!series.value) return
  libraryStore.toggleFavorite({
    seriesId: series.value.id,
    title: series.value.title,
    coverUrl: series.value.cover_url,
    episodeCount: series.value.episode_count || episodes.value.length,
  })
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

function dmClock(ms: number): string {
  return formatDuration(ms / 1000)
}

function dmSpans(text: string): DmSpan[] {
  return splitSpans(text)
}

// --- 评论面板 ---
const commentGen = ref(0)

function resetComments() {
  commentList.value = []
  episodeLoadedLen.value = 0
  seriesLoadedLen.value = 0
  commentCursor.value = ''
  commentHasMore.value = false
  commentError.value = ''
  commentScore.value = ''
  commentScoreCount.value = 0
  replyMap.value = {}
  replyLoading.value = {}
  replyExpanded.value = {}
}

async function loadComments(reset = false) {
  const sid = seriesId.value
  const eid = currentEpisode.value?.id || ''
  if (!sid) return
  if (reset) resetComments()
  commentLoading.value = true
  commentError.value = ''
  const gen = ++commentGen.value
  try {
    const cursor = reset ? '' : commentCursor.value
    const res =
      commentSub.value === 'episode'
        ? await api.episodeComments(sid, eid, cursor)
        : await api.seriesComments(sid, cursor)
    if (gen !== commentGen.value) return
    const items = res.items || []
    if (reset) {
      commentList.value = items
    } else {
      const seen = new Set(commentList.value.map((c) => c.id))
      for (const it of items) {
        if (!seen.has(it.id)) commentList.value.push(it)
      }
    }
    if (commentSub.value === 'episode') {
      episodeLoadedLen.value = commentList.value.length
      episodeTotal.value = Math.max(episodeTotal.value, res.total || 0, commentList.value.length)
    } else {
      seriesLoadedLen.value = commentList.value.length
      seriesTotal.value = Math.max(seriesTotal.value, res.total || 0, commentList.value.length)
    }
    commentCursor.value = res.cursor || ''
    commentHasMore.value = res.has_more
    commentScore.value = res.score || ''
    commentScoreCount.value = res.score_count || 0
  } catch (e: any) {
    if (gen !== commentGen.value) return
    commentError.value = e?.message || '评论加载失败，请重试'
  } finally {
    if (gen === commentGen.value) commentLoading.value = false
  }
}

function loadDanmaku(ep: Episode) {
  const sid = seriesId.value
  if (!sid || !ep.id || danmakuLoading.value || danmakuLoaded.value) return
  danmakuLoading.value = true
  api
    .danmaku(sid, ep.id)
    .then((res) => {
      if (currentEpisode.value?.id !== ep.id) return
      danmakuList.value = (res.items || []).sort((a, b) => a.offset_ms - b.offset_ms)
      danmakuTotal.value = res.total || 0
      danmakuLoaded.value = true
    })
    .catch(() => {})
    .finally(() => {
      if (currentEpisode.value?.id === ep.id) danmakuLoading.value = false
    })
}

function openDanmaku() {
  activePanel.value = 'danmaku'
  const ep = currentEpisode.value
  if (ep && !danmakuLoaded.value && !danmakuLoading.value) loadDanmaku(ep)
}

function openComments() {
  activePanel.value = 'comments'
  if (!commentLoading.value && !commentList.value.length && !commentError.value) {
    loadComments(true)
  }
}

function switchCommentSub(sub: 'episode' | 'series') {
  if (commentSub.value === sub) return
  commentSub.value = sub
  loadComments(true)
}

const { spinVisible: commentSpin } = useInfiniteScroll({
  sentinel: commentSentinel,
  count: computed(() => commentList.value.length),
  can: () => commentHasMore.value && !commentLoading.value && commentList.value.length > 0,
  onLoadMore: () => loadComments(false),
})

async function toggleReplies(c: Comment) {
  const sid = seriesId.value
  const eid = currentEpisode.value?.id || ''
  if (replyExpanded.value[c.id]) {
    replyExpanded.value = { ...replyExpanded.value, [c.id]: false }
    return
  }
  replyExpanded.value = { ...replyExpanded.value, [c.id]: true }
  if (replyMap.value[c.id]) return
  replyLoading.value = { ...replyLoading.value, [c.id]: true }
  try {
    const res =
      commentSub.value === 'episode'
        ? await api.episodeCommentReplies(sid, eid, c.id)
        : await api.seriesCommentReplies(sid, c.id)
    replyMap.value = { ...replyMap.value, [c.id]: res.items || [] }
  } catch {
    replyMap.value = { ...replyMap.value, [c.id]: [] }
  } finally {
    replyLoading.value = { ...replyLoading.value, [c.id]: false }
  }
}

function commentSpans(text: string): DmSpan[] {
  return splitSpans(text)
}

function dmNear(d: Danmaku): boolean {
  const t = d.offset_ms / 1000
  return currentSec.value > 0 && t >= currentSec.value - 2 && t <= currentSec.value + 3
}

function seekDanmaku(ms: number): void {
  playerRef.value?.seekTo?.(ms / 1000)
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
            :danmaku-list="danmakuList"
            :danmaku-enabled="danmakuEnabled"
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
            @update:danmaku-enabled="(v) => (danmakuEnabled = v)"
            @update:auto-next="(v) => (autoNext = v)"
            @update:playback-rate="(v) => (playbackRate = v)"
            @retry="currentEpisode && selectEpisode(currentEpisode, true)"
            @time-update="onPlayerTimeUpdate"
            @request-preload-next="handlePreloadNext"
          />

          <!-- Controls Toolbar under Video -->
          <div class="control-bar">
            <div class="ctrl-group">
              <button class="btn btn-sm ctrl-btn" :disabled="!hasPrev" @click="goPrev">
                <SkipBack :size="14" />
                上一集
              </button>
              <button class="btn btn-sm btn-primary ctrl-btn" :disabled="!hasNext" @click="goNext">
                下一集
                <SkipForward :size="14" />
              </button>
              <button
                class="btn btn-sm ctrl-btn"
                :class="{ 'btn-active': danmakuEnabled }"
                @click="danmakuEnabled = !danmakuEnabled"
              >
                <MessageSquareText :size="14" />
                弹幕{{ danmakuEnabled ? '开' : '关' }}
                <span v-if="danmakuList.length" class="mini-count">({{ danmakuList.length }})</span>
              </button>
            </div>

            <div class="ctrl-group">
              <select
                v-if="playback?.streams?.length"
                class="ctrl-select quality-select"
                aria-label="清晰度"
                :value="selectedToken"
                @change="switchQuality(($event.target as HTMLSelectElement).value)"
              >
                <option
                  v-for="s in playback.streams"
                  :key="s.token"
                  :value="s.token"
                  :disabled="!streamPlayable(s)"
                >
                  {{ s.definition }}
                  {{ streamPlayable(s) ? (s.codec ? ` · ${s.codec === 'bytevc1' ? 'HEVC' : s.codec}` : '') : ' · 暂不可播' }}
                </option>
              </select>

              <select
                class="ctrl-select"
                aria-label="播放倍速"
                :value="playbackRate"
                @change="playbackRate = Number(($event.target as HTMLSelectElement).value)"
              >
                <option :value="0.75">0.75x</option>
                <option :value="1">1.0x</option>
                <option :value="1.25">1.25x</option>
                <option :value="1.5">1.5x</option>
                <option :value="2">2.0x</option>
              </select>

              <button
                v-if="canDownloadVMP4"
                class="btn btn-sm ctrl-btn"
                :disabled="downloading"
                title="下载当前分集（后端解密后保存到本机 Downloads）"
                @click="doDownload"
              >
                <Download :size="14" />
                {{ downloading ? '下载中…' : '下载' }}
              </button>
              <a
                v-else-if="downloadHref && !downloadDisabled"
                :href="downloadHref"
                class="btn btn-sm ctrl-btn"
                title="下载当前分集（已自动解密为明文 MP4）"
              >
                <Download :size="14" />
                下载
              </a>
              <button
                v-else-if="downloadHref"
                disabled
                class="btn btn-sm ctrl-btn"
                title="该分集需 ffmpeg 解密/合并，服务端未安装 ffmpeg，暂不支持下载"
              >
                <Download :size="14" />
                下载（需安装 ffmpeg）
              </button>

              <button
                v-if="currentEpisode"
                class="btn btn-sm ctrl-btn ctrl-icon-btn"
                title="重新解析播放地址"
                aria-label="重新解析播放地址"
                @click="selectEpisode(currentEpisode, true)"
              >
                <RefreshCw :size="14" />
              </button>
            </div>

            <!-- 解码路线切换：vff（后端 ffmpeg 直喂）/ vmp4（后端 pure-go 直喂）/ vffmse（前端 MSE 单 sb）/ vffmse-dual（前端 MSE 双 sb）/ 两条全局轴，独立一行靠右对齐。 -->
            <div v-if="canSwitchRoute" class="ctrl-group ctrl-row-end">
              <select
                class="ctrl-select"
                aria-label="解码路线"
                :value="activeRoute"
                title="vff：ffmpeg 库内解密重封装直喂；vmp4：纯 Go 按需解密直喂；MSE 单 SB：单 SourceBuffer 混装；MSE 双 SB：视/音双 SourceBuffer 分轨；全局轴：分片 tfdt 自带整集绝对位置，前端 offset 置 0"
                @change="switchRoute(($event.target as HTMLSelectElement).value as RouteChoice)"
              >
                <option v-if="activeStream?.vmp4_url" value="vmp4">后端・流式解密・pure-golang</option>
                <option v-if="canVffgo" value="vffgo">后端・独立端口直喂・pure-golang (vffgo)</option>
                <option v-if="activeStream?.vff_url" value="vff">后端・流式解密・ffmpeg</option>
                <option v-if="canVffMseTs" value="vffmse-dual-global-ts">前端・MSE・双 SB・全局轴 + 前端・本地解密・pure-TS</option>
                <option v-if="activeStream?.vffmse_url" value="vffmse-dual-global-go">前端・MSE・双 SB・全局轴 + 后端・流式解密・pure-golang</option>
                <option v-if="activeStream?.vffmse_url" value="vffmse-dual-global">前端・MSE・双 SB・全局轴 + 后端・流式解密・ffmpeg</option>
                <option v-if="activeStream?.vffmse_url" value="vffmse-global">前端・MSE・单 SB・全局轴 + 后端・流式解密・ffmpeg</option>
                <option v-if="activeStream?.vffmse_url" value="vffmse-dual">前端・MSE・双 SB + 后端・流式解密・ffmpeg</option>
                <option v-if="activeStream?.vffmse_url" value="vffmse">前端・MSE・单 SB + 后端・流式解密・ffmpeg</option>
              </select>
            </div>
          </div>

          <!-- Series Info Card -->
          <section class="info-card">
            <div class="info-top">
              <div>
                <h1 class="series-title">
                  {{ series.title }}
                  <span v-if="currentEpisode" class="ep-now">第 {{ currentEpisode.number }} 集</span>
                </h1>
                <div class="meta-line">
                  <span v-if="series.right_text">{{ series.right_text }}</span>
                  <span v-else-if="episodes.length">共 {{ episodes.length }} 集</span>
                  <span v-if="series.heat" class="meta-icon">
                    <Flame :size="13" />
                    {{ formatCount(series.heat) }} 热度
                  </span>
                  <span v-if="series.play_count" class="meta-icon">
                    <Eye :size="13" />
                    {{ formatCount(series.play_count) }} 播放
                  </span>
                  <span v-if="activeStream?.protected" class="meta-icon drm-note">
                    <Lock :size="12" />
                    {{ drmLabel }}
                  </span>
                </div>
              </div>

              <button class="btn" :class="{ 'btn-primary': isFav }" @click="toggleFavorite">
                <BookmarkCheck v-if="isFav" :size="16" />
                <Bookmark v-else :size="16" />
                {{ isFav ? '已追剧' : '加入片单' }}
              </button>
            </div>

            <div v-if="series.rows?.length" class="tags-row">
              <span v-for="(r, idx) in series.rows" :key="idx" class="info-tag">{{ r.text }}</span>
            </div>

            <p v-if="series.description" class="series-desc">{{ series.description }}</p>

            <div v-if="seasons?.seasons?.length" class="seasons-bar">
              <div class="seasons-head">
                <span class="seasons-title">全系列季</span>
                <span v-if="seasonsFormat" class="tag season-format" :class="seasonsFormat === '漫剧' ? 'is-comic' : 'is-live'">{{ seasonsFormat }}</span>
                <span class="seasons-count">共 {{ seasons.seasons.length }} 部</span>
              </div>
              <div class="card-grid">
                <component
                  :is="isSeasonOnline(s) ? 'RouterLink' : 'div'"
                  v-for="s in seasons.seasons"
                  :key="s.series_id"
                  :to="isSeasonOnline(s) ? `/watch/${s.series_id}` : undefined"
                  class="season-card"
                  :class="{ active: isCurrentSeason(s), coming: !isSeasonOnline(s) }"
                >
                  <span class="season-cover">
                    <CoverImage
                      :src="s.cover_url"
                      :alt="s.title || `第${s.index}季`"
                      :fallback-text="(s.title || `第${s.index}季`).slice(0, 2)"
                    />
                  </span>
                  <span class="season-meta">
                    <span class="season-title-row">
                      <span class="season-title" :title="s.title || `第${s.index}季`">{{ s.title || `第${s.index}季` }}</span>
                      <span v-if="isCurrentSeason(s)" class="tag tag-current">正在观看</span>
                    </span>
                    <span class="season-sub">
                      <span v-if="s.episode_count">全 {{ s.episode_count }} 集</span>
                      <span v-if="s.score" class="season-score">{{ s.score }}</span>
                      <span v-if="s.created_at" class="season-date">{{ formatDateLabel(s.created_at) }}</span>
                      <span v-if="!isSeasonOnline(s)">待上线</span>
                    </span>
                  </span>
                </component>
              </div>
            </div>

            <div v-if="adaptationsLoading || adaptations.length" class="seasons-bar">
              <div class="seasons-head">
                <span class="seasons-title">同原著不同版</span>
                <span v-if="!adaptationsLoading" class="seasons-count">共 {{ adaptations.length }} 部</span>
              </div>

              <div v-if="adaptationsLoading" class="adapt-skeleton">
                <div class="sk-card" v-for="n in 2" :key="n">
                  <span class="sk-cover"></span>
                  <span class="sk-lines"><span class="sk-line w70"></span><span class="sk-line w40"></span></span>
                </div>
                <div class="sk-mask">
                  <span class="list-spinner"></span>
                  <span class="sk-text">加载中…</span>
                </div>
              </div>

              <div v-else class="adapt-sections">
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
          </section>
        </div>

        <!-- Right: Episode Selector Panel -->
        <aside ref="panelRef" class="episodes-panel">
          <div class="panel-tabs">
            <button
              class="panel-tab"
              :class="{ active: activePanel === 'episodes' }"
              @click="activePanel = 'episodes'"
            >
              选集
            </button>
            <button
              class="panel-tab"
              :class="{ active: activePanel === 'danmaku' }"
              @click="openDanmaku"
            >
              弹幕{{ danmakuTotal || danmakuList.length ? ` ${danmakuTotal || danmakuList.length}` : '' }}
            </button>
            <button
              class="panel-tab"
              :class="{ active: activePanel === 'comments' }"
              @click="openComments"
            >
              评论{{ episodeTotal || episodeLoadedLen ? ` ${episodeTotal || episodeLoadedLen}` : '' }}
            </button>
          </div>

          <div v-if="activePanel === 'episodes'">
            <div class="ep-panel-head">
              <div class="ep-head-left">
                <h2>选集</h2>
                <span class="ep-count">
                  {{ currentEpisode ? `${currentEpisode.number} / ` : '' }}{{ episodes.length }} 集
                </span>
              </div>
              <label class="toggle-label">
                <input v-model="autoNext" type="checkbox" />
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
                @click="resumeSeconds = 0; selectEpisode(ep)"
              >
                <span class="ep-num">{{ ep.number }}</span>
                <span v-if="ep.duration_seconds" class="ep-dur">{{ formatDuration(ep.duration_seconds) }}</span>
              </button>
            </div>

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
          </div>

          <div v-if="activePanel === 'danmaku'" class="dm-panel">
            <div class="dm-toolbar">
              <span class="dm-count">
                共 {{ danmakuTotal || danmakuList.length }} 条 · 已获取 {{ danmakuList.length }} 条
              </span>
              <button
                class="dm-toggle"
                :class="{ on: danmakuEnabled }"
                @click="danmakuEnabled = !danmakuEnabled"
              >
                屏幕弹幕 {{ danmakuEnabled ? '开' : '关' }}
              </button>
            </div>
            <div v-if="danmakuList.length" class="dm-list">
              <button
                v-for="(d, i) in danmakuList"
                :key="d.id || i"
                class="dm-row"
                :class="{ near: dmNear(d) }"
                @click="seekDanmaku(d.offset_ms)"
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
            <div v-else class="dm-empty">本集暂无弹幕</div>
          </div>

          <div v-if="activePanel === 'comments'" class="cm-panel">
            <div class="cm-chips">
              <button
                class="cm-chip"
                :class="{ active: commentSub === 'episode' }"
                @click="switchCommentSub('episode')"
              >
                本集评论{{ episodeTotal || episodeLoadedLen ? ` ${episodeTotal || episodeLoadedLen}` : '' }}
              </button>
              <button
                class="cm-chip"
                :class="{ active: commentSub === 'series' }"
                @click="switchCommentSub('series')"
              >
                剧评{{ seriesTotal || seriesLoadedLen ? ` ${seriesTotal || seriesLoadedLen}` : '' }}
              </button>
            </div>
            <div v-if="commentSub === 'series' && commentScore" class="cm-score-bar">
              <span class="cm-score-value">{{ commentScore }} 分</span>
              <span v-if="commentScoreCount > 0" class="cm-score-count">{{ commentScoreCount }} 人评分</span>
            </div>

            <div v-if="commentLoading && !commentList.length" class="cm-empty">正在加载评论…</div>
            <div v-else-if="commentError" class="cm-empty">
              <span>{{ commentError }}</span>
              <button class="cm-retry" @click="loadComments(true)">重试</button>
            </div>
            <template v-else>
              <div v-if="commentList.length" class="cm-list">
                <div v-for="c in commentList" :key="c.id" class="cm-row">
                  <img
                    v-if="c.avatar_url"
                    class="cm-avatar"
                    :src="proxyImg(c.avatar_url)"
                    :alt="c.author"
                  />
                  <span v-else class="cm-avatar cm-avatar-fallback">{{ c.author.slice(0, 1) }}</span>
                  <div class="cm-body">
                    <div class="cm-head">
                      <span class="cm-author">{{ c.author }}</span>
                      <span v-if="c.score" class="cm-score">{{ c.score }} 分</span>
                    </div>
                    <div class="cm-text">
                      <template v-for="(span, si) in commentSpans(c.text)" :key="si">
                        <span v-if="span.kind === 'emoji'" class="cm-emoji">{{ span.value }}</span>
                        <template v-else>{{ span.value }}</template>
                      </template>
                    </div>
                    <div class="cm-meta">
                      <span class="cm-time">{{ formatAgo(c.created_at) }}</span>
                      <span v-if="c.likes && c.likes > 0" class="cm-likes">♡ {{ c.likes }}</span>
                    </div>
                    <button
                      v-if="c.reply_count && c.reply_count > 0"
                      class="cm-reply-toggle"
                      @click="toggleReplies(c)"
                    >
                      {{ replyExpanded[c.id] ? '收起' : `展开 ${c.reply_count} 条回复` }}
                    </button>
                    <div v-if="replyExpanded[c.id]" class="cm-replies">
                      <div v-if="replyLoading[c.id]" class="cm-empty-sm">载入回复中…</div>
                      <div v-for="r in replyMap[c.id] || []" :key="r.id" class="cm-row reply">
                        <img
                          v-if="r.avatar_url"
                          class="cm-avatar sm"
                          :src="proxyImg(r.avatar_url)"
                          :alt="r.author"
                        />
                        <span v-else class="cm-avatar sm cm-avatar-fallback">{{ r.author.slice(0, 1) }}</span>
                        <div class="cm-body">
                          <div class="cm-head">
                            <span v-if="r.reply_to" class="cm-reply-to">▸ {{ r.reply_to }}</span>
                            <span class="cm-author">{{ r.author }}</span>
                          </div>
                          <div class="cm-text">
                            <template v-for="(span, si) in commentSpans(r.text)" :key="si">
                              <span v-if="span.kind === 'emoji'" class="cm-emoji">{{ span.value }}</span>
                              <template v-else>{{ span.value }}</template>
                            </template>
                          </div>
                          <div class="cm-meta">
                            <span class="cm-time">{{ formatAgo(r.created_at) }}</span>
                            <span v-if="r.likes && r.likes > 0" class="cm-likes">♡ {{ r.likes }}</span>
                          </div>
                        </div>
                      </div>
                    </div>
                  </div>
                </div>
                <div ref="commentSentinel" class="list-sentinel" />
              </div>
              <div v-else class="cm-empty">{{ commentSub === 'episode' ? '本集暂无评论' : '暂无剧评' }}</div>
              <div class="cm-footer">
                <span v-show="commentSpin" class="list-spinner" aria-label="加载中" />
                <span v-if="commentList.length && !commentHasMore" class="cm-footer-note">已经到底了</span>
              </div>
            </template>
          </div>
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

.toggle-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--text-secondary);
  cursor: pointer;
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

.info-card {
  padding: 18px 20px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
}

.info-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 14px;
  flex-wrap: wrap;
}

.series-title {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
  line-height: 1.35;
}

.ep-now {
  font-size: 14px;
  font-weight: 500;
  color: var(--accent);
  margin-left: 8px;
}

.meta-line {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 14px;
  margin-top: 8px;
  font-size: 13px;
  color: var(--text-secondary);
}

.meta-icon {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.drm-note {
  color: var(--success);
}

.tags-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 12px;
}

.info-tag {
  font-size: 12px;
  color: var(--text-secondary);
  background: var(--bg-surface);
  padding: 3px 9px;
  border-radius: 5px;
}

.series-desc {
  margin: 14px 0 0;
  font-size: 14px;
  color: var(--text-secondary);
  line-height: 1.65;
}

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

.season-card.active {
  background: var(--accent-soft);
  border-color: rgba(229, 72, 77, 0.42);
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

.tag-current {
  height: 22px;
  padding: 0 8px;
  border-radius: 11px;
  display: inline-flex;
  align-items: center;
  background: rgba(229, 72, 77, 0.12);
  color: var(--accent);
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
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

/* 加载态骨架：两列长条 + 居中 loading */
.adapt-skeleton {
  position: relative;
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px 12px;
}
.adapt-skeleton .sk-card {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border);
  background: var(--bg-surface);
}
.adapt-skeleton .sk-cover {
  width: 56px;
  height: 76px;
  border-radius: 8px;
  flex: none;
  background: linear-gradient(90deg, var(--bg-elevated) 25%, var(--bg-surface) 50%, var(--bg-elevated) 75%);
  background-size: 200% 100%;
  animation: shimmer 1.4s infinite;
}
.adapt-skeleton .sk-lines {
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}
.adapt-skeleton .sk-line {
  height: 14px;
  border-radius: 4px;
  background: linear-gradient(90deg, var(--bg-elevated) 25%, var(--bg-surface) 50%, var(--bg-elevated) 75%);
  background-size: 200% 100%;
  animation: shimmer 1.4s infinite;
}
.adapt-skeleton .sk-line.w70 {
  width: 70%;
}
.adapt-skeleton .sk-line.w40 {
  width: 40%;
  height: 11px;
}
.adapt-skeleton .sk-mask {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  background: rgba(12, 13, 16, 0.55);
  border-radius: 12px;
}
.adapt-skeleton .sk-text {
  font-size: 12px;
  color: var(--text-secondary);
}

.episodes-panel {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  padding: 16px;
  display: flex;
  flex-direction: column;
}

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
}

.cm-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cm-chips {
  display: flex;
  gap: 8px;
}

.cm-chip {
  flex: none;
  padding: 5px 12px;
  border-radius: 14px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-muted);
  font-size: 12px;
  cursor: pointer;
}

.cm-chip.active {
  background: var(--accent-soft);
  color: var(--accent);
  border-color: var(--accent);
}

.cm-score-bar {
  display: flex;
  align-items: baseline;
  gap: 8px;
  margin: 10px 2px 2px;
}

.cm-score-value {
  color: var(--accent);
  font-size: 18px;
  font-weight: 600;
}

.cm-score-count {
  color: var(--text-muted);
  font-size: 12px;
}

.cm-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cm-row {
  display: flex;
  gap: 10px;
  padding: 10px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-strong);
}

.cm-row.reply {
  background: transparent;
  border: none;
  padding: 6px 0 6px 2px;
}

.cm-avatar {
  flex: none;
  width: 34px;
  height: 34px;
  border-radius: 50%;
  object-fit: cover;
  background: var(--bg-elevated);
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 14px;
  color: var(--accent);
}

.cm-avatar.sm {
  width: 26px;
  height: 26px;
  font-size: 12px;
}

.cm-body {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.cm-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
}

.cm-author {
  color: var(--text);
  font-weight: 500;
}

.cm-reply-to {
  color: var(--text-muted);
}

.cm-score {
  color: var(--accent);
}

.cm-text {
  font-size: 13px;
  line-height: 1.45;
  color: var(--text);
  white-space: pre-wrap;
  word-break: break-word;
}

.cm-emoji {
  font-size: 1.3em;
  vertical-align: -0.15em;
}

.cm-meta {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 12px;
  color: var(--text-muted);
}

.cm-reply-toggle {
  align-self: flex-start;
  margin-top: 2px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}

.cm-replies {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 6px;
  padding-left: 4px;
}

.cm-empty-sm {
  font-size: 12px;
  color: var(--text-muted);
  padding: 4px 0;
}

.cm-empty {
  padding: 32px 0;
  text-align: center;
  font-size: 13px;
  color: var(--text-muted);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
}

.cm-retry {
  padding: 5px 14px;
  border-radius: 8px;
  border: 1px solid var(--accent);
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}

.cm-footer {
  display: flex;
  justify-content: center;
  padding: 6px 0;
}

.cm-more {
  padding: 6px 16px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-muted);
  font-size: 12px;
  cursor: pointer;
}

.cm-footer-note {
  font-size: 12px;
  color: var(--text-muted);
}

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
