import { ref, computed, type Ref } from 'vue'
import { api, type Danmaku, type Episode } from '@/api/client'
import { prefsStore } from '@/stores/prefs'

/**
 * 弹幕 controller：弹幕浮动字幕层（DanmakuLayer）与右侧弹幕面板共享的单一数据源。
 * 状态与请求/行为封在 composable 内，宿主只注入当前集、剧 id、当前进度与 seek 回调，
 * controller 不直接碰 DOM、不直接持有播放器句柄。
 */
export interface UseDanmakuOptions {
  /** 取当前集（最新值，用于竞态校验） */
  getEpisode: () => Episode | null
  /** 取当前剧 id */
  getSeriesId: () => string
  /** 播放器当前进度（秒），controller 只读，用于面板 near 高亮判断 */
  currentSec: Ref<number>
  /** 跳转到指定秒，由宿主包播放器 seekTo 句柄注入 */
  seekTo: (sec: number) => void
}

export function useDanmaku(opts: UseDanmakuOptions) {
  const { getEpisode, getSeriesId, currentSec, seekTo } = opts

  const list = ref<Danmaku[]>([])
  const total = ref(0)
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref('')
  const hasMore = ref(false)

  // 开关持久化在 prefsStore，读写内聚在 controller；开启且未加载时补拉一次。
  const enabled = computed({
    get: () => prefsStore.danmakuEnabled,
    set: (v: boolean) => {
      prefsStore.danmakuEnabled = v
      const ep = getEpisode()
      if (v && ep && !loaded.value && !loading.value) load()
    },
  })

  function load(force = false) {
    const ep = getEpisode()
    const sid = getSeriesId()
    if (!sid || !ep || !ep.id || loading.value || (loaded.value && !force)) return
    loading.value = true
    error.value = ''
    api
      .danmaku(sid, ep.id)
      .then((res) => {
        if (getEpisode()?.id !== ep.id) return
        list.value = (res.items || []).sort((a, b) => a.offset_ms - b.offset_ms)
        total.value = res.total || 0
        hasMore.value = !!res.has_more
        loaded.value = true
      })
      .catch((e) => {
        if (getEpisode()?.id !== ep.id) return
        error.value = e?.message || '弹幕加载失败，请重试'
      })
      .finally(() => {
        if (getEpisode()?.id === ep.id) loading.value = false
      })
  }

  function reload() {
    load(true)
  }

  function setEnabled(v: boolean) {
    enabled.value = v
  }

  function toggle() {
    enabled.value = !enabled.value
  }

  function seek(ms: number) {
    seekTo(ms / 1000)
  }

  function reset() {
    list.value = []
    total.value = 0
    loaded.value = false
    loading.value = false
    error.value = ''
    hasMore.value = false
  }

  return {
    list,
    total,
    loading,
    loaded,
    error,
    hasMore,
    enabled,
    load,
    reload,
    setEnabled,
    toggle,
    seek,
    reset,
  }
}
