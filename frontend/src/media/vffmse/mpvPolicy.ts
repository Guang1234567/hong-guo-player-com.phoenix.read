// MpvDemuxPolicy：首任决策实现，参数与判定对照 mpv demux 层默认值。
//
// 对照来源（mpv-ref）：
//   - demuxer-readahead-secs (min_secs)        mpv 默认 1.0s 预读下限（包队列实时水位）
//   - demuxer-hysteresis-secs (hyst_secs)      默认 0     达到下限后停读余量
//   - demuxer-max-bytes (max_bytes)            默认 150MB 前向上限（片级预留）
//   - demuxer-max-back-bytes (max_bytes_bw)    默认 50MB  后向上限（片级预留）
//   - demuxer-backward-playback-step           默认 60s   回退步长 / 后向保留窗口
//   - seek 落点                                AVSEEK_FLAG_BACKWARD，回退到不晚于目标的关键帧
//
// 片级 MSE 与 mpv 线程队列的差异：mpv 按字节 / 包排队列，这里按播放秒记账；字节上限
// 暂留字段，片级淘汰按后向时间窗口映射。网络层单片重试次数 mpv 无对应，取保守通用值。
//
// 预读水位映射调整：mpv 的 1s 是细粒度包队列的实时水位；这里后端单片约 2s 才回一片，
// 若照搬 1s 会出现「快到分片末端才补下一片」。秒口径放宽到 8s（≈4 片），一轮泵连续
// 补到播放头前方 8s，弱网下也能留出超前缓冲。

import type { DemuxPolicy } from './policy'

export interface MpvPolicyParams {
  /** 预读下限：前缓冲尾部距播放头不足此秒数继续取片（min_secs）。 */
  readaheadSecs: number
  /** 后向保留窗口：淘汰早于 播放头-backSeekSizeSecs 的缓冲（back_seek_size）。 */
  backSeekSizeSecs: number
  /** 单片最大重试次数（网络层保守值，非 mpv 选项）。 */
  maxRetries: number
  /** 退避基数毫秒，按次数线性递增（非 mpv 选项）。 */
  backoffBaseMs: number
}

export const MPV_POLICY_DEFAULTS: MpvPolicyParams = {
  readaheadSecs: 10.0,
  backSeekSizeSecs: 60,
  maxRetries: 4,
  backoffBaseMs: 600,
}

export class MpvDemuxPolicy implements DemuxPolicy {
  private readonly p: MpvPolicyParams

  constructor(params: Partial<MpvPolicyParams> = {}) {
    this.p = { ...MPV_POLICY_DEFAULTS, ...params }
  }

  shouldPrefetchAhead(now: number, bufferedEnd: number): boolean {
    // 前缓冲尾部距播放头不足预读下限 → 继续预取；bufferedEnd 落后于 now 视为空档。
    return bufferedEnd - now < this.p.readaheadSecs
  }

  evictCutoff(now: number): number {
    return Math.max(0, now - this.p.backSeekSizeSecs)
  }

  maxRetries(): number {
    return this.p.maxRetries
  }

  backoffMs(attempt: number): number {
    return this.p.backoffBaseMs * attempt
  }

  shouldEnded(now: number, bufferedEnd: number, durationSec: number): boolean {
    // 时长未知（<=0）时保守不判结束，避免过早 EoS 卡住后续 seek。
    if (!(durationSec > 0)) return false
    // 前缓冲补到接近整集结尾，且播放头落在缓冲覆盖范围内 → 结束流。
    return bufferedEnd >= durationSec - 0.1 && now <= bufferedEnd + 0.1
  }
}
