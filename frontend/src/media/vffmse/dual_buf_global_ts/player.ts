// 双 SB 全局轴·纯 TypeScript 通路会话工厂（薄外壳）。
//
// 编排完全复用 dual_buf_global 的双 SB 引擎（双 SourceBuffer、泵、水位、双槽交接逻辑零
// 复制）；取件源换成本地 TS 源（VffMseDualGlobalTsSource）：浏览器内拉上游密文 Range、
// CENC 逐样本解密、本地组双轨 fMP4，不经后端组片 handler，不依赖 ffmpeg / 纯 Go 后端出口。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createMseContext } from '../../playerSession'
import { createVffMseDualGlobalEngine } from '../dual_buf_global/engine'
import { VffMseDualGlobalTsSource } from './source'

/** 纯 TS 双 SB 全局轴资格判定：MSE 可用、有直连上游 URL、编码可播、非独立音轨、未被标记不可代理。 */
export function canAttemptDualGlobalTs(stream: StreamOption | null | undefined): boolean {
  if (!stream) return false
  if (typeof MediaSource === 'undefined') return false
  if (!stream.direct_url) return false
  if (isUnsupportedCodec(stream.codec)) return false
  if (stream.has_separate_audio) return false
  if (stream.proxy_supported === false) return false
  return true
}

/** 纯 TS 双 SB 全局轴通路：本地解密 + 本地组片，双 SourceBuffer 分轨追加。 */
export function createVffMseDualGlobalTsPlayer(
  video: HTMLVideoElement,
  stream: StreamOption,
): BasePlayerSession {
  return createPlayerSession(() => createMseContext(video, stream), (ctx) =>
    createVffMseDualGlobalEngine(ctx, {
      source: new VffMseDualGlobalTsSource(stream, ctx.signal),
      mode: 'vffmse-dual-global-ts',
    }),
  )
}
