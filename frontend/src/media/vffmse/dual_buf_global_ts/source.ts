// 双 SB 全局轴·纯 TypeScript 本地源：不经过后端组片 handler。
//
// 与 dual_buf_global（后端 ffmpeg 库内 demux/remux）、dual_buf_global_go（后端纯 Go
// 定位 + 回源解密 + 组 fMP4）出口契约一致：双轨 init / 双轨 fMP4 分片 + 下一关键帧锚点头。
// 差异在取件侧：本源在浏览器内完成 moov 样本表解析、Range 回源密文、CENC-AES-CTR 逐样本
// 解密、本地组双轨 fMP4；编排仍复用 dual_buf_global 的双 SB 引擎。
//
// 时间轴口径与纯 Go 通路对齐全局连续轴：分片 tfdt baseDecodeTime 取样本表整集绝对 DTS
// （cencMp4.buildMediaSegment 已按 samples[0].dts 写绝对基准），前端两条 SB 的
// timestampOffset 恒置 0；锚点走呈现轴 PTS（PTS = Dts + CtsOffset）。
//
// 定位 / 双轨区间 / 锚点算法移植自后端 dual_buf_global_go/segment.go：
//   - seekTick ≥ 0：上一片回传的下一关键帧 PTS 无损刻度，先精确匹配，否则 BACKWARD 到
//     PTS 不大于刻度的最近关键帧；
//   - 否则 seekPts ≥ 0：呈现秒换算视频 timescale 刻度后 BACKWARD；
//   - 音频按视频段首末 DTS 秒对齐游标，避免续片重复前段音频样本。

import type { StreamOption } from '@/api/client'
import { createCencDecryptor, type CencDecryptor } from '../../aesCtr'
import {
  buildInitSegment,
  buildMediaSegment,
  locateMoovBox,
  parseMoov,
  type Mp4Sample,
  type ParsedMp4,
  type ParsedTrack,
} from '../../cencMp4'
import type {
  VffMseDualGlobalInitResult,
  VffMseDualGlobalPlayResult,
} from '../dual_buf_global/types'

/** 一次 play 定位出的双轨样本区间与下一关键帧锚点（对齐 Go placedSegment）。 */
interface PlacedSegment {
  vSamples: Mp4Sample[]
  aSamples: Mp4Sample[]
  nextKeyPtsSec: number
  nextKeyTick: number
}

/** 样本呈现轴 PTS 刻度：PTS = Dts + CtsOffset（轨 timescale 内）。 */
function samplePtsTick(s: Mp4Sample): number {
  return s.dts + s.ctsOffset
}

/** 按 seek 入参在静态视频样本表上 BACKWARD 定位落点关键帧；返回落点下标、其后第一个关键帧下标（到尾为 -1）。 */
function locateKeyFrame(
  video: ParsedTrack,
  seekPts: number,
  seekTick: number,
): { hit: number; nextKey: number } {
  const samples = video.samples
  const ts = video.timescale
  const syncIdx: number[] = []
  for (let i = 0; i < samples.length; i++) {
    if (samples[i].isSync || i === 0) syncIdx.push(i)
  }
  let hit = syncIdx[0] ?? 0

  if (seekTick >= 0) {
    for (const i of syncIdx) {
      const t = samplePtsTick(samples[i])
      if (t === seekTick) {
        hit = i
        break
      }
      if (t <= seekTick) hit = i
    }
  } else if (seekPts >= 0 && ts > 0) {
    const target = seekPts * ts
    for (const i of syncIdx) {
      if (samplePtsTick(samples[i]) <= target) hit = i
      else break
    }
  }

  let nextKey = -1
  for (const i of syncIdx) {
    if (i > hit) {
      nextKey = i
      break
    }
  }
  return { hit, nextKey }
}

/** 定位本片双轨样本区间：视频从落点关键帧到下一关键帧前；音频按视频段首末时间对齐游标。 */
function placeSegment(manifest: ParsedMp4, seekPts: number, seekTick: number): PlacedSegment | null {
  const video = manifest.videoTrack
  if (!video || video.samples.length === 0) return null

  const { hit, nextKey } = locateKeyFrame(video, seekPts, seekTick)
  const vEnd = nextKey >= 0 ? nextKey : video.samples.length
  const vSamples = video.samples.slice(hit, vEnd)
  if (vSamples.length === 0) return null

  const seg: PlacedSegment = {
    vSamples,
    aSamples: [],
    nextKeyPtsSec: -1,
    nextKeyTick: -1,
  }

  if (nextKey >= 0) {
    const n = video.samples[nextKey]
    seg.nextKeyTick = samplePtsTick(n)
    if (video.timescale > 0) seg.nextKeyPtsSec = seg.nextKeyTick / video.timescale
  }

  const audio = manifest.audioTrack
  if (audio && audio.samples.length > 0) {
    const aSamples = audio.samples
    const aTs = audio.timescale
    const vTs = video.timescale
    let startSec = 0
    let endSec = 0
    if (vTs > 0) {
      startSec = vSamples[0].dts / vTs
      const last = vSamples[vSamples.length - 1]
      endSec = (last.dts + last.duration) / vTs
    }
    let aStart = 0
    if (aTs > 0) {
      while (aStart < aSamples.length && aSamples[aStart].dts / aTs < startSec) aStart++
    }
    let aEnd = aStart
    if (aTs > 0) {
      while (aEnd < aSamples.length && aSamples[aEnd].dts / aTs < endSec) aEnd++
    }
    seg.aSamples = aSamples.slice(aStart, aEnd)
  }

  return seg
}

/** 按实际 Range 起始偏移从回源缓冲切出单个样本；越界直接抛错，避免静默截断出垃圾数据。 */
function sliceSample(raw: Uint8Array, baseStart: number, offset: number, size: number): Uint8Array {
  const rel = offset - baseStart
  if (size <= 0 || rel < 0 || rel + size > raw.byteLength) {
    throw new Error(`sample out of range: rel=${rel} size=${size} buf=${raw.byteLength}`)
  }
  return raw.subarray(rel, rel + size)
}

/**
 * 纯 TS 本地源实例：绑定一条流的上游直链 / 备链与中止信号。manifest（moov 样本表）与解密器
 * 懒加载，首次 fetchInit 时解析；后续 play 复用。seek / 交接时由 engine 调 markDirty 复位
 * 在途标记，样本表与解密器可复用。
 */
export class VffMseDualGlobalTsSource {
  private readonly stream: StreamOption
  private signal: AbortSignal
  private manifest: ParsedMp4 | null = null
  private decryptor: CencDecryptor | null = null
  private activeUrl = ''
  private seqNum = 1

  constructor(stream: StreamOption, signal: AbortSignal) {
    this.stream = stream
    this.signal = signal
  }

  /** seek / 交接后标记源失效：样本表、解密器与已命中上游直链均保留复用；直链随 stream 不变。 */
  markDirty(): void {
    // 预留复位点：当前无可失效的在途状态（URL 命中缓存跨 seek 复用）。
  }

  /** seek / 交接重建后刷新中止信号：旧 controller 已 abort，注入式单例源需改用当期新 signal。 */
  setSignal(signal: AbortSignal): void {
    this.signal = signal
  }

  private candidateUrls(): string[] {
    const c: string[] = []
    if (this.stream.direct_url) c.push(this.stream.direct_url)
    if (this.stream.backup_url && this.stream.backup_url !== this.stream.direct_url) {
      c.push(this.stream.backup_url)
    }
    return c
  }

  private async fetchRange(url: string, start: number, end: number): Promise<{ data: Uint8Array; start: number }> {
    const resp = await fetch(url, {
      headers: { Range: `bytes=${start}-${end}` },
      signal: this.signal,
    })
    if (resp.status === 416) throw new Error('CDN Range unsatisfiable (416)')
    if (!resp.ok) throw new Error(`CDN Range HTTP ${resp.status}`)

    // 校验 Range 是否被真正支持：206 按 Content-Range 对齐；200（网关忽略 Range）只有在
    // 带 Content-Range 或本就从 0 开始时才能对齐，否则样本偏移会整体错位。
    let actualStart = start
    const cr = resp.headers.get('Content-Range') || ''
    const m = /bytes\s+(\d+)-/.exec(cr)
    if (m) actualStart = Number(m[1])
    else if (resp.status !== 206 && start !== 0) {
      throw new Error('CDN ignored Range request (200 without Content-Range)')
    }
    const data = new Uint8Array(await resp.arrayBuffer())
    return { data, start: actualStart }
  }

  /** 拉首部 moov 并解析样本表；主备链依次尝试。加密轨缺密钥时抛错。 */
  private async ensureManifest(): Promise<ParsedMp4> {
    if (this.manifest) return this.manifest

    const urls = this.candidateUrls()
    if (urls.length === 0) throw new Error('TS dual-global: no direct_url for local fetch')

    let moovBytes: Uint8Array | null = null
    let moovOffsetInBuf = 0
    let moovSize = 0
    let lastErr: unknown = null

    for (const url of urls) {
      try {
        const prefixRes = await this.fetchRange(url, 0, 524287)
        const prefix = prefixRes.data
        const loc = locateMoovBox(prefix)
        if (!loc) throw new Error('moov atom not at file start')
        if (loc.start + loc.size <= prefix.byteLength) {
          moovBytes = prefix
          moovOffsetInBuf = loc.start
          moovSize = loc.size
        } else {
          const restRes = await this.fetchRange(url, prefix.byteLength, loc.start + loc.size - 1)
          const combined = new Uint8Array(prefix.byteLength + restRes.data.byteLength)
          combined.set(prefix, 0)
          combined.set(restRes.data, prefix.byteLength)
          moovBytes = combined
          moovOffsetInBuf = loc.start
          moovSize = loc.size
        }
        this.activeUrl = url
        break
      } catch (e) {
        lastErr = e
      }
    }

    if (!moovBytes || !this.activeUrl) {
      throw lastErr instanceof Error ? lastErr : new Error('TS dual-global: failed to fetch moov from CDN')
    }

    const parsed = parseMoov(moovBytes, moovOffsetInBuf, moovSize)
    if (!parsed.videoTrack || parsed.videoTrack.samples.length === 0) {
      throw new Error('TS dual-global: no playable video track parsed')
    }

    const encrypted = Boolean(parsed.videoTrack.encrypted || parsed.audioTrack?.encrypted)
    if (encrypted) {
      if (!this.stream.key_hex) throw new Error('TS dual-global: missing CENC key for encrypted stream')
      this.decryptor = await createCencDecryptor(this.stream.key_hex)
    }

    this.manifest = parsed
    return parsed
  }

  /** 取一轨本片样本的解密明文：按样本覆盖区间一次 Range 回源密文，逐样本切片解密。 */
  private async plainPayloads(track: ParsedTrack, samples: Mp4Sample[]): Promise<Uint8Array[]> {
    const payloads: Uint8Array[] = new Array(samples.length)
    if (samples.length === 0) return payloads

    let minOff = samples[0].offset
    let maxOff = samples[0].offset + samples[0].size
    for (const s of samples.slice(1)) {
      if (s.offset < minOff) minOff = s.offset
      if (s.offset + s.size > maxOff) maxOff = s.offset + s.size
    }

    const range = await this.fetchRange(this.activeUrl, minOff, maxOff - 1)
    const raw = range.data
    const baseStart = range.start

    for (let i = 0; i < samples.length; i++) {
      const s = samples[i]
      const slice = sliceSample(raw, baseStart, s.offset, s.size)
      if (track.encrypted && this.decryptor && s.iv) {
        payloads[i] = await this.decryptor.decrypt(slice, s.iv, s.subsamples)
      } else {
        payloads[i] = slice
      }
    }
    return payloads
  }

  /** 双轨 init 段：[videoInit][audioInit]；init 不含媒体包、无 tfdt。 */
  async fetchInit(): Promise<VffMseDualGlobalInitResult> {
    const parsed = await this.ensureManifest()
    const video = buildInitSegment(parsed.videoTrack!)
    const audio = parsed.audioTrack ? buildInitSegment(parsed.audioTrack) : null
    return { video, audio, durationSec: parsed.durationSec }
  }

  /** 一片双轨 moof+mdat。target.tick 为上一片边界关键帧 PTS 无损刻度；否则按 target.ptsSec 呈现秒定位。 */
  async fetchPlay(target: { ptsSec: number; tick: number }): Promise<VffMseDualGlobalPlayResult> {
    const parsed = await this.ensureManifest()
    const tick = Number.isFinite(target.tick) && target.tick >= 0 ? Math.floor(target.tick) : -1
    const sec = Number.isFinite(target.ptsSec) && target.ptsSec > 0 ? target.ptsSec : 0

    const seg = placeSegment(parsed, sec, tick)
    if (!seg || seg.vSamples.length === 0) {
      throw new Error(`TS dual-global: empty segment @${sec.toFixed(2)}s tick=${tick}`)
    }

    const vPayloads = await this.plainPayloads(parsed.videoTrack!, seg.vSamples)
    const video = buildMediaSegment(parsed.videoTrack!.id, this.seqNum++, seg.vSamples, vPayloads)

    let audio: Uint8Array | null = null
    if (parsed.audioTrack && seg.aSamples.length > 0) {
      const aPayloads = await this.plainPayloads(parsed.audioTrack, seg.aSamples)
      audio = buildMediaSegment(parsed.audioTrack.id, this.seqNum++, seg.aSamples, aPayloads)
    }

    return {
      video,
      audio,
      nextKeyPtsSec: seg.nextKeyPtsSec,
      nextKeyPtsTick: seg.nextKeyTick,
    }
  }
}
