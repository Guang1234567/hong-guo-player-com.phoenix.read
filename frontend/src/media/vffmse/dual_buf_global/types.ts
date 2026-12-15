// 双 SB 全局连续轴通路：共享类型定义。
//
// 与旧双 sb 通路（片内归零 + 各轨 timestampOffset 拼轴）不同：本通路两条轨分片 tfdt 都由后端
// 回写成整集绝对位置，前端 videoSb / audioSb 的 offset 均恒置 0，因此回传结果不再带各轨
// 起点 DTS 秒。
//
// body 布局仍为 [视频块][音频块]，各轨字节长度走 X-Video-Bytes / X-Audio-Bytes，前端按长度切分。
// 锚点口径与旧通路一致：续片锚点走呈现轴 PTS（nextKeyPtsTick 原始刻度无损回传喂库；
// nextKeyPtsSec 仅作水位 / currentTime 同轴比较）。

/** 双轨 init 段取数结果；音频轨缺失时 audio 为 null。 */
export interface VffMseDualGlobalInitResult {
  video: Uint8Array
  audio: Uint8Array | null
  /** 整集标称时长秒（静态表 mvhd/视频轨累计）；<0 未回传，前端按剧集元数据兜底。 */
  durationSec: number
}

/** 一片双轨 fMP4 取片结果（全局轴口径）。 */
export interface VffMseDualGlobalPlayResult {
  video: Uint8Array
  audio: Uint8Array | null
  nextKeyPtsSec: number
  nextKeyPtsTick: number
}
