// vffmse 共享资格判定（薄外壳收敛点）。
//
// 四条 MSE 通路（单/双 sb × offset/global）资格一致：只判定 MSE 可用、有 vffmse_url、
// 编码可播、非独立音轨、未被后端标记不可代理。各通路私有编排与工厂分别收敛到各自子文件夹：
//   - single_buf_offset/player.ts  单 sb offset（旧片内归零 + offset 拼轴）；
//   - dual_buf_offset/player.ts     双 sb offset；
//   - single_buf_global/player.ts  单 sb 全局连续轴；
//   - dual_buf_global/player.ts    双 sb 全局连续轴。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'

/** vffmse 资格判定：MSE 可用、有 vffmse_url、编码可播、非独立音轨、未被后端标记不可代理。 */
export function canAttemptVffMse(stream: StreamOption): boolean {
  if (typeof MediaSource === 'undefined') return false
  if (!stream.vffmse_url) return false
  if (isUnsupportedCodec(stream.codec)) return false
  if (stream.has_separate_audio) return false
  if (stream.proxy_supported === false) return false
  return true
}
