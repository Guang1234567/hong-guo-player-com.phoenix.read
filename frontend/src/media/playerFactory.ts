// 播放器工厂：按偏好解析播放引擎——直喂（vff offset 口径 / vmp4 全局轴，<video>.src）
// 与 vffmse 系 MSE 引擎统一经本工厂产出 BasePlayerSession。
//
// SeamlessPlayer 只依赖 BasePlayerSession 接口与本工厂，不直接引用各引擎实现；
// 各引擎互斥，切换时由组件调用旧实例的 dispose() 释放资源。

import type { StreamOption } from '@/api/client'
import { pickRemuxRoute } from '@/api/client'
import { prefsStore } from '@/stores/prefs'
import { canAttemptVff, createVffPlayer } from './direct/vff/player'
import { canAttemptVmp4, createVmp4Player } from './direct/vmp4/player'
import { canAttemptVffgo, createVffgoPlayer } from './direct/vffgo/player'
import { canAttemptVffMse } from './vffmse/vffmsePlayer'
import { createVffMseOffsetPlayer } from './vffmse/single_buf_offset/player'
import { createVffMseDualOffsetPlayer } from './vffmse/dual_buf_offset/player'
import { createVffMseGlobalPlayer } from './vffmse/single_buf_global/player'
import { createVffMseDualGlobalPlayer } from './vffmse/dual_buf_global/player'
import { createVffMseDualGlobalGoPlayer } from './vffmse/dual_buf_global_go/player'
import { createVffMseDualGlobalTsPlayer, canAttemptDualGlobalTs } from './vffmse/dual_buf_global_ts/player'
import type { BasePlayerSession, PlayerMode } from './playerSession'

/**
 * 判定当前流默认选用哪种引擎；返回 null 表示所选路线不可用（组件标错，不自动兜底）。
 *
 * 路线隔离约定：
 *  - 选中 vffmse 时只评估 vffmse，条件不满足直接返回 null，不自动回退 remux 纯 Go（vmp4）；
 *    运行期失败由引擎重试到上限后抛 fatal，同样不跨路线降级。
 *  - 切到别的路线只能由用户在下拉里显式选择，触发整集重载或引擎热切换。
 */
function resolveMode(stream: StreamOption): PlayerMode | null {
  // 用户选中 vffmse 系四条 MSE 通路（单 sb / 双 sb / 两个全局轴变体）：条件具备则沿用，
  // 不具备就地返回 null，不向后回落。四条通路资格一致（同 vffmse_url）。
  const vffMseModes: PlayerMode[] = ['vffmse', 'vffmse-dual', 'vffmse-global', 'vffmse-dual-global', 'vffmse-dual-global-go', 'vffmse-dual-global-ts']
  if (vffMseModes.includes(prefsStore.playbackMode as PlayerMode)) {
    const m = prefsStore.playbackMode as PlayerMode
    // 纯 TS 本地组片通路资格基于直连上游 URL，不走 vffmse_url 后端会话。
    if (m === 'vffmse-dual-global-ts') return canAttemptDualGlobalTs(stream) ? m : null
    return canAttemptVffMse(stream) ? m : null
  }

  // vffgo：binding 建会话的独立随机端口直喂通路，钥匙取 stream.token（不读 vffgo_url）。
  // 无 Wails 桥（纯浏览器）或流不具备 vffgo 条件时，回退 remux 直喂路线，不锁死报错。
  if (prefsStore.playbackMode === 'vffgo') {
    if (canAttemptVffgo(stream)) return 'vffgo'
    const remux = pickRemuxRoute(stream, prefsStore.remuxRoute)
    return remux ? remux.route : null
  }

  // 非 vffmse 偏好：评估直喂（vff 库 remux offset 口径 / vmp4 纯 Go 全局轴）。
  const remux = pickRemuxRoute(stream, prefsStore.remuxRoute)
  return remux ? remux.route : null
}

/**
 * 创建对应引擎实例。返回 null 表示所选路线不具备条件；组件就地标错，
 * 不因 vffmse 不可用而自动切到另一条路线。
 *
 * @param forceMode 显式指定引擎（动态切换 vffmse 系时传入）；留空则按偏好解析。
 */
export function createPlayer(
  video: HTMLVideoElement,
  stream: StreamOption,
  forceMode?: PlayerMode | null,
): BasePlayerSession | null {
  const mode = forceMode ?? resolveMode(stream)
  if (mode === 'vff' && canAttemptVff(stream)) {
    return createVffPlayer(video, stream)
  }
  if (mode === 'vmp4' && canAttemptVmp4(stream)) {
    return createVmp4Player(video, stream)
  }
  if (mode === 'vffgo' && canAttemptVffgo(stream)) {
    return createVffgoPlayer(video, stream)
  }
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
  if (mode === 'vffmse-dual-global-ts' && canAttemptDualGlobalTs(stream)) {
    return createVffMseDualGlobalTsPlayer(video, stream)
  }
  return null
}
