// 播放器工厂：按用户偏好、ffmpeg 可用性与流条件，选择 direct / proxy / vffmse 引擎。
//
// SeamlessPlayer 只依赖 BasePlayerSession 接口与本工厂，不直接引用各引擎实现；
// 三类引擎互斥，切换时由组件调用旧实例的 dispose() 释放资源。
//
// vffmse 是独立的分段 MSE 引擎（后端 libavformat demux + 关键帧分片），默认不参与
// 自动选择，仅在显式 forceMode='vffmse'（用户在切换入口选中）时启用。

import type { StreamOption } from '@/api/client'
import { prefsStore } from '@/stores/prefs'
import { runtimeStore } from '@/stores/runtime'
import { createDirectPlayer, canAttemptDirect } from './directPlayer'
import { createProxyPlayer, canAttemptProxy } from './proxyMsePlayer'
import { canAttemptVffMse } from './vffmse/vffmsePlayer'
import { createVffMseOffsetPlayer } from './vffmse/single_buf_offset/player'
import { createVffMseDualOffsetPlayer } from './vffmse/dual_buf_offset/player'
import { createVffMseGlobalPlayer } from './vffmse/single_buf_global/player'
import { createVffMseDualGlobalPlayer } from './vffmse/dual_buf_global/player'
import { createVffMseDualGlobalGoPlayer } from './vffmse/dual_buf_global_go/player'
import type { BasePlayerSession, PlayerMode } from './playerSession'

/**
 * 判定当前流默认选用哪种引擎；返回 null 表示所选路线不可用（组件标错，不自动兜底）。
 *
 * 路线隔离约定：
 *  - 选中 vffmse 时只评估 vffmse，条件不满足直接返回 null，不自动回退 proxy / direct /
 *    remux 纯 Go（vmp4）；运行期失败由引擎重试到上限后抛 fatal，同样不跨路线降级。
 *  - 切到别的路线只能由用户在下拉里显式选择，触发整集重载或引擎热切换。
 */
function resolveMode(stream: StreamOption): PlayerMode | null {
  const ffmpegOk = runtimeStore.value.ffmpegAvailable !== false

  // 用户选中 vffmse 系四条 MSE 通路（单 sb / 双 sb / 两个全局轴变体）：条件具备则沿用，
  // 不具备就地返回 null，不向后回落。四条通路资格一致（同 vffmse_url）。
  const vffMseModes: PlayerMode[] = ['vffmse', 'vffmse-dual', 'vffmse-global', 'vffmse-dual-global', 'vffmse-dual-global-go']
  if (vffMseModes.includes(prefsStore.playbackMode as PlayerMode)) {
    return canAttemptVffMse(stream) ? (prefsStore.playbackMode as PlayerMode) : null
  }

  const preferProxy = prefsStore.playbackMode === 'proxy' && ffmpegOk

  if (!preferProxy && canAttemptDirect(stream)) return 'direct'
  if (canAttemptProxy(stream)) return 'proxy'
  if (canAttemptDirect(stream)) return 'direct'
  return null
}

/**
 * 创建对应引擎实例。返回 null 表示所选路线不具备条件；组件就地标错，
 * 不因 vffmse/proxy/direct 不可用而自动切到另一条路线。
 *
 * @param forceMode 显式指定引擎（动态切换 direct / proxy / vffmse 时传入）；留空则按偏好与环境解析。
 */
export function createPlayer(
  video: HTMLVideoElement,
  stream: StreamOption,
  forceMode?: PlayerMode | null,
): BasePlayerSession | null {
  const mode = forceMode ?? resolveMode(stream)
  if (mode === 'vffmse' && canAttemptVffMse(stream)) {
    return createVffMseOffsetPlayer(video, stream)
  }
  if (mode === 'vffmse-dual' && canAttemptVffMse(stream)) {
    return createVffMseDualOffsetPlayer(video, stream)
  }
  if (mode === 'vffmse-global' && canAttemptVffMse(stream)) {
    return createVffMseGlobalPlayer(video, stream)
  }
  if (mode === 'vffmse-dual-global' && canAttemptVffMse(stream)) {
    return createVffMseDualGlobalPlayer(video, stream)
  }
  if (mode === 'vffmse-dual-global-go' && canAttemptVffMse(stream)) {
    return createVffMseDualGlobalGoPlayer(video, stream)
  }
  if (mode === 'direct' && canAttemptDirect(stream)) {
    return createDirectPlayer(video, stream)
  }
  if (mode === 'proxy' && canAttemptProxy(stream)) {
    return createProxyPlayer(video, stream)
  }
  return null
}
