// 双 SB 全局轴·纯 Golang 后端通路会话工厂（薄外壳）。
//
// 编排完全复用 dual_buf_global 的双 SB 引擎（双 SourceBuffer、泵、水位、双槽交接逻辑零
// 复制）；仅把后端出口路由段指向纯 Go 通路（dual_global_go_init / dual_global_go_play）。
// 后端为静态样本表定位 + 按需 Range 回源解密 + 纯 Go 组 fMP4，不依赖 ffmpeg 库/进程。

import type { StreamOption } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createMseContext } from '../../playerSession'
import { canAttemptVffMse } from '../vffmsePlayer'
import { createVffMseDualGlobalEngine } from '../dual_buf_global/engine'

/** 纯 Go 双 SB 全局轴后端出口路由段。 */
const GO_PATHS = { init: 'dual_global_go_init', play: 'dual_global_go_play' }

/** 纯 Go 双 SB 全局轴通路：分轨双块 + videoSb / audioSb 两条 SourceBuffer，复用全局轴引擎。 */
export function createVffMseDualGlobalGoPlayer(video: HTMLVideoElement, stream: StreamOption): BasePlayerSession {
  return createPlayerSession(() => createMseContext(video, stream), (ctx) =>
    createVffMseDualGlobalEngine(ctx, {
      transportPaths: GO_PATHS,
      mode: 'vffmse-dual-global-go',
    }),
  )
}

export { canAttemptVffMse as canAttemptVffMseDualGlobalGo }
