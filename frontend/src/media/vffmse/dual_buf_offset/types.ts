// 双 SB offset（旧通路）三层：共享类型定义。
//
// 与 dual_buf_global（全局连续轴）并列：本通路视频、音频各持一个独立 fMP4，body 统一布局
// [视频块][音频块]，各轨字节长度与起点 DTS 解码秒走响应头，前端按长度切分、分别 append 到
// videoSb / audioSb，并按各轨起点 DTS 秒设 timestampOffset 拼轴。
//
// 双轴口径与全局轴一致：喂库入参 / 续片锚点走呈现轴 PTS（刻度无损回传；秒值仅给
// currentTime、buffered 同轴水位比较）；分片起点回传走解码轴 DTS，仅用于各轨
// SourceBuffer.timestampOffset 对齐 tfdt 基准。B 帧重排差（ctsOffset）留在帧内，
// 不进 offset、不进水位。

/** 双轨 init 段取数结果；音频轨缺失时 audio 为 null。 */
export interface VffMseDualOffsetInitResult {
  video: Uint8Array
  audio: Uint8Array | null
  /** 整集标称时长秒（静态表 mvhd/视频轨累计）；<0 未回传，前端按剧集元数据兜底。 */
  durationSec: number
}

/**
 * 一片双轨 fMP4 取片结果（offset 拼轴口径，双轴分列）。
 * - videoStartDtsSec / audioStartDtsSec：本片各轨起点 **DTS 解码轴秒**；fMP4 单片被
 *   muxer 基准化到片内近 0，前端用对应 sb 的 timestampOffset 对齐回该解码位置。<0 未回传。
 * - nextKeyPtsSec：本片之后下一关键帧 **PTS 呈现轴秒**；仅用于水位 / currentTime 同轴
 *   比较。<0 表示已到结尾、无下一片。
 * - nextKeyPtsTick：同一关键帧 **PTS 原始流刻度整数**；下一片原样回传 seek_tick 喂库，
 *   不经「刻度→秒→刻度」浮点往返。<0 无锚点。
 */
export interface VffMseDualOffsetPlayResult {
  video: Uint8Array
  audio: Uint8Array | null
  videoStartDtsSec: number
  audioStartDtsSec: number
  nextKeyPtsSec: number
  nextKeyPtsTick: number
}
