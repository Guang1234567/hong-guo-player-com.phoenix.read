// 单 SB offset（旧通路）三层：共享类型定义。
//
// 与 single_buf_global（全局连续轴）并列：本通路分片保持「片内归零 + 前端 timestampOffset
// 按起点 DTS 秒拼轴」的旧口径。
//
// 双轴口径：喂库入参 / 续片锚点走呈现轴 PTS（刻度无损回传；秒值仅给 currentTime、buffered
// 同轴水位比较）；分片起点回传走解码轴 DTS，仅用于 MSE timestampOffset 对齐 tfdt 基准。

/** init 段取数结果（ftyp+moov）。 */
export interface VffMseOffsetInitResult {
  bytes: Uint8Array
  /** 整集标称时长秒（静态表 mvhd/视频轨累计）；<0 未回传，前端回退 video.duration。 */
  durationSec: number
}

/**
 * 一片 fMP4 取片结果（offset 拼轴口径，双轴分列）。
 * - segStartDtsSec：本片起点 **DTS 解码轴秒**（首视频包 DTS）；fMP4 单片被 muxer 基准化到
 *   片内近 0，前端用 SourceBuffer.timestampOffset 把本片对齐回该解码位置（与 tfdt 同轴）。
 *   <0 表示后端未回传。
 * - nextKeyPtsSec：本片之后下一关键帧 **PTS 呈现轴秒**；仅用于前端水位 / currentTime 同轴
 *   比较。<0 表示已到结尾、无下一片。
 * - nextKeyPtsTick：同一关键帧 **PTS 原始流刻度整数**；下一片原样回传 seek_tick 喂库，
 *   不经「刻度→秒→刻度」浮点往返（往返会压低关键帧刻度，BACKWARD 错退上一 GOP）。<0 无锚点。
 */
export interface VffMseOffsetPlayResult {
  bytes: Uint8Array
  segStartDtsSec: number
  nextKeyPtsSec: number
  nextKeyPtsTick: number
}
