// vffmse 会话工厂（薄外壳）。
//
// 私有编排全在 vffmse/engine*.ts；本工厂只做资格判定 + 装配共享上下文与引擎适配器，
// 与 directPlayer / proxyMsePlayer 保持同一薄外壳形状，产出统一 BasePlayerSession。
//
// 单 / 双 sb 两条通路并存（节奏 2 并行）：
//   - createVffMsePlayer   单 sb：视频+音频混装进同一个 fMP4，一条合并 SourceBuffer（engine.ts）；
//   - createVffMseDualPlayer 双 sb：视频、音频分轨双块，videoSb / audioSb 各一条（engine_dual.ts）。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import type { BasePlayerSession } from '../playerSession'
import { createPlayerSession } from '../playerSession'
import { createVffMseEngine } from './engine'
import { createVffMseDualEngine } from './engine_dual'

/** vffmse 资格判定：MSE 可用、有 vffmse_url、编码可播、非独立音轨、未被后端标记不可代理。 */
export function canAttemptVffMse(stream: StreamOption): boolean {
  if (typeof MediaSource === 'undefined') return false
  if (!stream.vffmse_url) return false
  if (isUnsupportedCodec(stream.codec)) return false
  if (stream.has_separate_audio) return false
  if (stream.proxy_supported === false) return false
  return true
}

/** 单 sb 通路：混装 fMP4 + 一条合并 SourceBuffer。 */
export function createVffMsePlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(video, stream, (ctx) => createVffMseEngine(ctx))
}

/** 双 sb 通路：分轨双块 + videoSb / audioSb 两条 SourceBuffer。 */
export function createVffMseDualPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(video, stream, (ctx) => createVffMseDualEngine(ctx))
}
