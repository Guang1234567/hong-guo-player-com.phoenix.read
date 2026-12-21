// 双 SB offset（旧通路）会话工厂（薄外壳）。
//
// 资格判定复用旧 vffmse 通路的 canAttemptVffMse；私有编排在本目录 engine.ts，本工厂只装配
// 共享上下文。视频、音频分轨双块，videoSb / audioSb 两条 SourceBuffer，片内归零后按各轨
// 起点 DTS 秒拼轴。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createMseContext } from '../../playerSession'
import { canAttemptVffMse } from '../vffmsePlayer'
import { createVffMseDualOffsetEngine } from './engine'

/** 双 SB offset 通路：分轨双块 + videoSb / audioSb 两条 SourceBuffer。 */
export function createVffMseDualOffsetPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(() => createMseContext(video, stream), (ctx) => createVffMseDualOffsetEngine(ctx))
}

export { canAttemptVffMse as canAttemptVffMseDualOffset }
