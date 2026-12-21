// 双 SB 全局轴会话工厂（薄外壳）。
//
// 资格判定复用旧 vffmse 通路的 canAttemptVffMse；私有编排在本目录 engine.ts，本工厂只装配
// 共享上下文。视频、音频分轨双块，videoSb / audioSb 两条 SourceBuffer，分片自带绝对基准。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createMseContext } from '../../playerSession'
import { canAttemptVffMse } from '../vffmsePlayer'
import { createVffMseDualGlobalEngine } from './engine'

/** 双 SB 全局轴通路：分轨双块 + videoSb / audioSb 两条 SourceBuffer。 */
export function createVffMseDualGlobalPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(() => createMseContext(video, stream), (ctx) => createVffMseDualGlobalEngine(ctx))
}

export { canAttemptVffMse as canAttemptVffMseDualGlobal }
