// 后端代理 MSE 会话工厂（薄外壳）。
//
// 全部引擎私有编排（单合并 SourceBuffer、整清单泵、seek、整条流回退）都在 createProxyAdapter
// 适配器闭包内；本工厂只负责装配共享上下文与适配器，与 directPlayer 保持同一薄外壳形状。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from './playerSession'
import { createPlayerSession } from './playerSession'
import { createProxyAdapter } from './playerSourceProxy'

// 重新导出，保持既有引用路径可用。
export { canAttemptProxy } from './playerSourceProxy'

export function createProxyPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(video, stream, (ctx) => createProxyAdapter(ctx))
}
