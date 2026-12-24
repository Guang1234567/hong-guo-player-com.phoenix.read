import { reactive, watch } from 'vue'
import type { RemuxRoute } from '@/api/client'

/** 播放模式：后端 remux 直喂路线（vff/vmp4）或前端 MSE 引擎通路。旧 proxy/direct MSE 兜底已移除。 */
export type PlaybackMode =
  | RemuxRoute
  | 'vffgo'
  | 'vffmse'
  | 'vffmse-dual'
  | 'vffmse-global'
  | 'vffmse-dual-global'
  | 'vffmse-dual-global-go'
  | 'vffmse-dual-global-ts'

export interface PlayerPrefs {
  volume: number
  muted: boolean
  playbackRate: number
  danmakuEnabled: boolean
  autoNext: boolean
  preferredDefinition: string
  playbackMode: PlaybackMode
  remuxRoute: RemuxRoute
}

const PREFS_KEY = 'ohg_player_prefs_v1'

const defaults: PlayerPrefs = {
  volume: 1,
  muted: false,
  playbackRate: 1,
  danmakuEnabled: true,
  autoNext: true,
  preferredDefinition: '',
  // 默认纯 Go 后端 remux 直喂（vmp4）；vffmse 系为前端 MSE 引擎通路。
  playbackMode: 'vmp4',
  // remux 路线：vff（ffmpeg 库）/ vmp4（纯 Go），默认纯 Go。
  remuxRoute: 'vmp4',
}

function loadPrefs(): PlayerPrefs {
  try {
    const raw = localStorage.getItem(PREFS_KEY)
    if (!raw) return { ...defaults }
    const parsed = JSON.parse(raw) as Partial<PlayerPrefs>
    const vol = typeof parsed.volume === 'number' && parsed.volume >= 0 && parsed.volume <= 1 ? parsed.volume : defaults.volume
    const rate =
      typeof parsed.playbackRate === 'number' && parsed.playbackRate >= 0.5 && parsed.playbackRate <= 3
        ? parsed.playbackRate
        : defaults.playbackRate
    return {
      volume: vol,
      muted: typeof parsed.muted === 'boolean' ? parsed.muted : defaults.muted,
      playbackRate: rate,
      danmakuEnabled: typeof parsed.danmakuEnabled === 'boolean' ? parsed.danmakuEnabled : defaults.danmakuEnabled,
      autoNext: typeof parsed.autoNext === 'boolean' ? parsed.autoNext : defaults.autoNext,
      preferredDefinition:
        typeof parsed.preferredDefinition === 'string' ? parsed.preferredDefinition : defaults.preferredDefinition,
      playbackMode:
        parsed.playbackMode === 'vff' ||
        parsed.playbackMode === 'vmp4' ||
        parsed.playbackMode === 'vffgo' ||
        parsed.playbackMode === 'vffmse' ||
        parsed.playbackMode === 'vffmse-dual' ||
        parsed.playbackMode === 'vffmse-global' ||
        parsed.playbackMode === 'vffmse-dual-global' ||
        parsed.playbackMode === 'vffmse-dual-global-go' ||
        parsed.playbackMode === 'vffmse-dual-global-ts'
          ? parsed.playbackMode
          : 'vmp4',
      remuxRoute: parsed.remuxRoute === 'vff' ? 'vff' : 'vmp4',
    }
  } catch {
    return { ...defaults }
  }
}

export const prefsStore = reactive<PlayerPrefs>(loadPrefs())

watch(
  () => ({ ...prefsStore }),
  (val) => {
    try {
      localStorage.setItem(PREFS_KEY, JSON.stringify(val))
    } catch {
      // ignore quota errors
    }
  },
  { deep: true },
)
