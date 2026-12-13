// vffmse 会话工厂（薄外壳）。
//
// 私有编排全在 vffmse/engine.ts；本工厂只做资格判定 + 装配共享上下文与引擎适配器，
// 与 directPlayer / proxyMsePlayer 保持同一薄外壳形状，产出统一 BasePlayerSession。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import type { BasePlayerSession } from '../playerSession'
import { createPlayerSession } from '../playerSession'
import { createVffMseEngine } from './engine'

/** vffmse 资格判定：MSE 可用、有 vffmse_url、编码可播、非独立音轨、未被后端标记不可代理。 */
export function canAttemptVffMse(stream: StreamOption): boolean {
  if (typeof MediaSource === 'undefined') return false
  if (!stream.vffmse_url) return false
  if (isUnsupportedCodec(stream.codec)) return false
  if (stream.has_separate_audio) return false
  if (stream.proxy_supported === false) return false
  return true
}

export function createVffMsePlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(video, stream, (ctx) => createVffMseEngine(ctx))
}
