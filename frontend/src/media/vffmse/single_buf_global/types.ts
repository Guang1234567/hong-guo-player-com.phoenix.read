// 单 SB 全局连续轴通路：共享类型定义。
//
// 与旧单 sb 通路（片内归零 + timestampOffset 拼轴）不同：本通路分片 tfdt 已由后端回写成整集
// 绝对位置，前端 SourceBuffer 的 offset 恒置 0，因此回传结果不再带起点 DTS 秒。
//
// 锚点口径与旧通路一致：续片锚点走呈现轴 PTS（nextKeyPtsTick 原始刻度无损回传喂库；
// nextKeyPtsSec 仅作水位 / currentTime 同轴比较）。

/** init 段取数结果（ftyp+moov）。 */
export interface VffMseGlobalInitResult {
  bytes: Uint8Array
  /** 整集标称时长秒（静态表 mvhd/视频轨累计）；<0 未回传，前端回退 video.duration。 */
  durationSec: number
}

/**
 * 一片 fMP4 取片结果（全局轴口径）。
 * - nextKeyPtsSec：本片之后下一关键帧 **PTS 呈现轴秒**；仅用于水位 / currentTime 同轴比较。<0 表示已到结尾。
 * - nextKeyPtsTick：同一关键帧 **PTS 原始流刻度整数**；下一片原样回传 seek_tick 喂库。<0 无锚点。
 */
export interface VffMseGlobalPlayResult {
  bytes: Uint8Array
  nextKeyPtsSec: number
  nextKeyPtsTick: number
}
