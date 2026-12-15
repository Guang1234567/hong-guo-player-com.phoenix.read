import { ref } from 'vue'
import { api, setMediaBase } from '@/api/client'
import { prefsStore } from '@/stores/prefs'

// ffmpeg 可用性在进程启动后不会中途变化，因此整个程序生命周期只探测一次。
// null = 启动检测尚未返回（未知）；true/false = 后端是否带可用 ffmpeg。
export const runtimeStore = ref({ ffmpegAvailable: null as boolean | null })

let inited = false

// initRuntimeStatus 在程序启动时调用一次，拉取服务端状态并缓存结果。
// 探测失败时保持 null（未知），不禁用后端代理，避免断网把用户锁死在直连。
export async function initRuntimeStatus() {
  if (inited) return
  inited = true
  try {
    const s = await api.status()
    runtimeStore.value.ffmpegAvailable = s.ffmpeg_available
    setMediaBase(s.media_base)
    // ffmpeg 不可用：vff（ffmpeg 库直喂）不具备条件，回落纯 Go vmp4；不再写旧 direct/proxy。
    if (!s.ffmpeg_available) {
      if (prefsStore.remuxRoute === 'vff') prefsStore.remuxRoute = 'vmp4'
      if (prefsStore.playbackMode === 'vff') prefsStore.playbackMode = 'vmp4'
    }
  } catch {
    runtimeStore.value.ffmpegAvailable = null
  }
}
