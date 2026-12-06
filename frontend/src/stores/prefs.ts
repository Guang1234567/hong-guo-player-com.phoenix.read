import { reactive, watch } from 'vue'

export type PlaybackMode = 'proxy' | 'direct'

export interface PlayerPrefs {
  volume: number
  muted: boolean
  playbackRate: number
  danmakuEnabled: boolean
  autoNext: boolean
  preferredDefinition: string
  playbackMode: PlaybackMode
}

const PREFS_KEY = 'ohg_player_prefs_v1'

const defaults: PlayerPrefs = {
  volume: 1,
  muted: false,
  playbackRate: 1,
  danmakuEnabled: true,
  autoNext: true,
  preferredDefinition: '',
  // Default: server-side ffmpeg decrypt -> plaintext stream to <video> (path 1)
  playbackMode: 'proxy',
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
      playbackMode: parsed.playbackMode === 'direct' ? 'direct' : 'proxy',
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
