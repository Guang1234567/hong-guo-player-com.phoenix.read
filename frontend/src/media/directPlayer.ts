// 直连 CENC-AES-CTR 会话工厂（薄外壳）。
//
// 全部引擎私有编排（双 SourceBuffer、滑动窗口泵、seek、淘汰、主备轮换/重试、Blob 兜底）
// 都在 createDirectAdapter 适配器闭包内；本工厂只负责装配共享上下文与适配器，
// 与 proxyMsePlayer 保持同一薄外壳形状。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from './playerSession'
import { createPlayerSession } from './playerSession'
import { createDirectAdapter, DirectPlaybackUnsupportedError } from './playerSourceDirect'

// 重新导出，保持既有引用路径可用。
export { DirectPlaybackUnsupportedError }
export { canAttemptDirect } from './playerSourceDirect'

export function createDirectPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(video, stream, (ctx) => createDirectAdapter(ctx))
}
