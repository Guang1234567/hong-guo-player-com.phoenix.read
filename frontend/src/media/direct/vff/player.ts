// vff 直喂会话工厂（薄外壳）。
//
// 资格判定：非独立音轨、无独立音轨分流、编码可播、未被后端标记不可代理，且存在
// vff_url。私有编排见 engine.ts，本工厂只装配共享上下文。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createBaseContext } from '../../playerSession'
import { createVffEngine } from './engine'

/** 通用直喂资格：编码 / 代理 / 分流校验，路线 url 由各工厂自行检查。 */
function directPlayable(stream: StreamOption): boolean {
  if (stream.has_separate_audio) return false
  if (stream.audio_url) return false
  if (stream.proxy_supported === false) return false
  if (isUnsupportedCodec(stream.codec)) return false
  return true
}

/** vff 资格：ffmpeg 库 remux 直喂路线可用。 */
export function canAttemptVff(stream: StreamOption): boolean {
  return directPlayable(stream) && !!stream.vff_url
}

/** 创建 vff 直喂会话实例。 */
export function createVffPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(() => createBaseContext(video, stream), (ctx) => createVffEngine(ctx))
}
