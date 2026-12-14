// vffmse 前端三层：共享类型定义。
//
// 形态乙（对齐 mpv demux）：后端不预切段、不出段清单。前端通路：
//   - {base}/init                          fMP4 初始化段（ftyp+moov）
//   - {base}/play?seek_tick=<刻度>           续片锚点：边界关键帧 PTS 原始刻度无损喂库
//   - {base}/play?seek_pts=<秒>              起播/拖拽：呈现轴 PTS 目标秒
// 音频内嵌在同一片 fMP4（无独立音轨入口），前端只有一条合并 SourceBuffer。
//
// 双轴口径：喂库入参 / 续片锚点走呈现轴 PTS（刻度无损回传；秒值仅给 currentTime、buffered
// 同轴水位比较）；分片起点回传走解码轴 DTS，仅用于 MSE timestampOffset 对齐 tfdt 基准。

/** 一路流的前端规整元信息（时长来自集级 PlaybackInfo 或 MSE 派生，不来自段清单）。 */
export interface VffMseStreamMeta {
  durationSec: number
  hasAudio: boolean
}

/**
 * 一片 fMP4 取片结果（双轴分列）。
 * - segStartDtsSec：本片起点 **DTS 解码轴秒**（首视频包 DTS）；fMP4 单片被 muxer 基准化到
 *   片内近 0，前端用 SourceBuffer.timestampOffset 把本片对齐回该解码位置（与 tfdt 同轴）。
 *   <0 表示后端未回传。
 * - nextKeyPtsSec：本片之后下一关键帧 **PTS 呈现轴秒**；仅用于前端水位 / currentTime 同轴
 *   比较。<0 表示已到结尾、无下一片。
 * - nextKeyPtsTick：同一关键帧 **PTS 原始流刻度整数**；下一片原样回传 seek_tick 喂库，
 *   不经「刻度→秒→刻度」浮点往返（往返会压低关键帧刻度，BACKWARD 错退上一 GOP）。<0 无锚点。
 */
export interface VffMsePlayResult {
  bytes: Uint8Array
  segStartDtsSec: number
  nextKeyPtsSec: number
  nextKeyPtsTick: number
}
