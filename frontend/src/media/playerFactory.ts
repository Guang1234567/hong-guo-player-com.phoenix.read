// 播放器工厂：按用户偏好、ffmpeg 可用性与流条件，选择 direct / proxy 引擎。
//
// SeamlessPlayer 只依赖 BasePlayerSession 接口与本工厂，不直接引用 directPlayer / proxyMsePlayer；
// 两类引擎互斥，切换时由组件调用旧实例的 dispose() 释放资源。

import type { StreamOption } from '@/api/client'
import { prefsStore } from '@/stores/prefs'
import { runtimeStore } from '@/stores/runtime'
import { createDirectPlayer, canAttemptDirect } from './directPlayer'
import { createProxyPlayer, canAttemptProxy } from './proxyMsePlayer'
import type { BasePlayerSession, PlayerMode } from './playerSession'

/** 判定当前流默认选用哪种引擎；返回 null 表示两类 MSE 引擎都不可用，需原生标签直喂兜底。 */
function resolveMode(stream: StreamOption): PlayerMode | null {
  const ffmpegOk = runtimeStore.value.ffmpegAvailable !== false
  const preferProxy = prefsStore.playbackMode === 'proxy' && ffmpegOk

  if (!preferProxy && canAttemptDirect(stream)) return 'direct'
  if (canAttemptProxy(stream)) return 'proxy'
  if (canAttemptDirect(stream)) return 'direct'
  return null
}

/**
 * 创建对应引擎实例。返回 null 时组件应走原生 <video>.src 直喂兜底链路。
 *
 * @param forceMode 显式指定引擎（动态切换 direct / proxy 时传入）；留空则按偏好与环境自动选择。
 */
export function createPlayer(
  video: HTMLVideoElement,
  stream: StreamOption,
  forceMode?: PlayerMode | null,
): BasePlayerSession | null {
  const mode = forceMode ?? resolveMode(stream)
  if (mode === 'direct' && canAttemptDirect(stream)) {
    return createDirectPlayer(video, stream)
  }
  if (mode === 'proxy' && canAttemptProxy(stream)) {
    return createProxyPlayer(video, stream)
  }
  return null
}
