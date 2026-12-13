// vffmse 前端三层：共享类型定义。
//
// 形态乙（对齐 mpv demux）：后端不预切段、不出段清单。前端只有两条通路：
//   - {base}/init            fMP4 初始化段（ftyp+moov）
//   - {base}/play?seek_dts=<秒>  按解码轴目标秒按需读出一片 fMP4（moof+mdat）
// 音频内嵌在同一片 fMP4（无独立音轨入口），前端只有一条合并 SourceBuffer。
// 续片链（起点回传、下一关键帧锚点）统一走 DTS 解码轴；播放头、缓冲、淘汰全部按
// 「秒」记账，不再有段索引 / 段区间概念。

/** 一路流的前端规整元信息（时长来自集级 PlaybackInfo 或 MSE 派生，不来自段清单）。 */
export interface VffMseStreamMeta {
  durationSec: number
  hasAudio: boolean
}

/**
 * 一片 fMP4 取片结果（全 DTS 解码轴）。
 * - segStartSec：本片起点 **DTS 解码轴秒**（首视频包 DTS）；fMP4 单片被 muxer 基准化到
 *   片内近 0，前端用 SourceBuffer.timestampOffset 把本片对齐回该解码位置。<0 表示
 *   后端未回传。
 * - nextKeySec：本片之后下一关键帧 **DTS 解码轴秒**；前端把它作为下一片 seek_dts 发回
 *   后端；<0 表示已到结尾、无下一片。
 */
export interface VffMsePlayResult {
  bytes: Uint8Array
  segStartSec: number
  nextKeySec: number
}
