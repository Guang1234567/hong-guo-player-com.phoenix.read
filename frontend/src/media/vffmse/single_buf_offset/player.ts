// 单 SB offset（旧通路）会话工厂（薄外壳）。
//
// 资格判定复用旧 vffmse 通路的 canAttemptVffMse（MSE 可用 / 有 vffmse_url / 编码可播 /
// 非独立音轨 / 未被后端标记不可代理）；私有编排在本目录 engine.ts，本工厂只装配共享上下文。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createMseContext } from '../../playerSession'
import { canAttemptVffMse } from '../vffmsePlayer'
import { createVffMseOffsetEngine } from './engine'

/** 单 SB offset 通路：混装 fMP4 + 一条合并 SourceBuffer，片内归零后按起点 DTS 秒拼轴。 */
export function createVffMseOffsetPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(() => createMseContext(video, stream), (ctx) => createVffMseOffsetEngine(ctx))
}

export { canAttemptVffMse as canAttemptVffMseOffset }
