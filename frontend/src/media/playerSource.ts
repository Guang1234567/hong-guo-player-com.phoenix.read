// 引擎适配器层（source，函数式）。
//
// 每个引擎一个适配器工厂函数，返回 playerSession 的 EngineAdapter 对象，接管自身的 SourceBuffer、
// 分片泵、seek、缓冲回收、失败重试与私有事件绑定；会话外壳（directPlayer / proxyMsePlayer）
// 只做薄委托，不再感知双轨 / 单轨、窗口预取等实现细节。私有状态收进工厂闭包。
//
// 与后端 internal/media/service.go 的 ServeMSE* 阶段一一对应的获取方法：
//
//  后端处理器                适配器获取方法
//  ServeMSEManifest  ↔      fetchManifest()
//  ServeMSEInit      ↔      fetchInit()
//  ServeMSEFrag      ↔      fetchFrag(index)
//  ServeMSEStream    ↔      fetchStream()
//
// proxy 源直接请求后端 fMP4 分片接口；direct 源直连 CDN，Range 取 GOP 后本地
// AES-128-CTR 解密并重封装为 fMP4。获取方法只出字节 / 元数据，MSE 编排留在同一适配器内。

import { StreamOption } from "@/api/client"
import { SessionContext, waitUpdateEnd } from "./playerSession"


export const MAX_SEGMENT_RETRIES = 4 // 连续段拉取/解密/追加失败的最大次数，超过则触发上层降级
export const RETRY_BACKOFF_MS = 600 // 段失败退避基数（线性递增）
export const MAX_FULL_BLOB_BYTES = 96 * 1024 * 1024 // 96 MiB safety cap for full-download Blob fallback

// --- 错误类型（保留 class：instanceof 判断依赖原型链） -----------------------

export class MseSessionUnsupportedError extends Error {
  constructor(message: string, playerMode: PlayerMode) {
    super(message)
    this.name = `${playerMode}MseSessionUnsupportedError`
  }
}

// --- 模块级工具 -----------------------------------------------------------

export function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

export interface MediaSourceCtorLike {
  new (): MediaSource
  isTypeSupported(type: string): boolean
}

function isIosWebKit(): boolean {
  if (typeof navigator === 'undefined') return false
  const ua = navigator.userAgent || ''
  if (/iP(hone|ad|od)/i.test(ua)) return true
  // iPadOS 13+ desktop UA
  return navigator.platform === 'MacIntel' && (navigator.maxTouchPoints || 0) > 1
}

export function getStandardMediaSource(): MediaSourceCtorLike | null {
  if (typeof window === 'undefined') return null
  if (isIosWebKit()) return null
  if (typeof MediaSource !== 'undefined') return MediaSource
  return null
}


// --- 引擎适配器接口 ----------------------------------------------------------

/** 播放引擎类型：直连本地解密 / 后端代理 MSE / vffmse 后端分段 MSE（单 sb / 双 sb）/ 全局轴两个变体。 */
export type PlayerMode =
  | 'direct'
  | 'proxy'
  | 'vffmse'
  | 'vffmse-dual'
  | 'vffmse-global'
  | 'vffmse-dual-global'
  | 'vffmse-dual-global-go'
  | 'vffmse-dual-global-ts'

/** 分片时间范围（用于 seek 定位）。 */
export interface PlayerSegmentRange {
  index: number
  startSec: number
  endSec: number
}

/** loadManifest 返回的只读元数据。 */
export interface PlayerManifest {
  durationSec: number
  fragmentCount: number
  encrypted: boolean
  hasAudio: boolean
  videoCodec: string
  segments: PlayerSegmentRange[]
}

/** fetchFragment 返回的单个媒体分片。 */
export interface PlayerFragment {
  index: number
  startSec: number
  endSec: number
  bytes: Uint8Array
}

export interface FragMeta {
    index: number
    start_sec: number
    end_sec: number
    size: number
}

interface TrackManifest {
    fragments: FragMeta[]
}

export interface ContainerManifest {
    streaming: boolean
    duration_sec?: number
    video?: TrackManifest | null
    audio?: TrackManifest | null
}

interface SourceManifest {
    durationSec: number
    segments: PlayerSegmentRange[]
}

export interface EngineSourceProvider {

      readonly mode: PlayerMode

      canAttempt(stream: StreamOption): boolean

      /** ↔ ServeMSEManifest：拉取服务端双轨分片清单；未缓存时返回 streaming 回退标记。 */
      fetchManifest(): Promise<ContainerManifest>

      /** ↔ ServeMSEInit：取指定轨道的 fMP4 初始化段（ftyp+moov）。 */
      fetchInit(track: 'video' | 'audio'): Promise<Uint8Array>

      /** ↔ ServeMSEFrag：取指定轨道第 index 个 moof+mdat 分片。 */
      fetchFrag(track: 'video' | 'audio', index: number): Promise<Uint8Array>

      /** ↔ ServeMSEStream：整条 fMP4 回退流（无分片表时由 reader 逐块追加）。 */
      fetchStream(): Promise<ReadableStream<Uint8Array>>
}

/**
 * 引擎适配器：各 source 工厂产出，接管自身的 SourceBuffer、分片泵、seek、缓冲回收与私有监听。
 * 会话外壳只负责把 BasePlayerSession 调用委托给上下文与适配器，不感知双轨 / 单轨、窗口预取等细节。
 */
export interface EngineAdapter {
  readonly mode: PlayerMode
  readonly isBlobMode: boolean

  /** 开始播放，可选从 startSec 起播；内部完成 MS/SB/init/泵/兜底。 */
  start(startSec?: number): Promise<void>
  /**
   * 显式 seek 到指定秒。MSE 分片流里目标不在缓冲段内时，浏览器会把 currentTime 当场
   * 钳回最近可播点，因此不能靠「先赋值 currentTime 再从 seeking 事件读目标」；引擎应
   * 直接记住目标秒、清缓冲按秒回源，待目标被新片覆盖后再拨播放头。未实现时会话层回退
   * 到原生 currentTime 赋值（可 Range 全量流用）。
   */
  seekTo?(sec: number): void
  //loadManifest(): Promise<PlayerManifest>
  //appendInit(): Promise<void>
  //fetchFragment(index: number): Promise<PlayerFragment>
  /** 可选：运行时解码失败后切到本地全量 Blob 解密（仅 direct 实现）。 */
  fallbackToBlob?(startSec?: number): Promise<void>
  /** 释放引擎私有资源（SB / MediaSource / objectUrl / 私有监听）。 */
  cleanup(): void
}

export function createEngineAdapter(ctx: SessionContext, sourceProvider: EngineSourceProvider): EngineAdapter {

    const state = {
        mediaSource: null as MediaSource | null,
        objectUrl: '',
        videoSb: null as SourceBuffer | null,
        audioSb: null as SourceBuffer | null,
        legacySb: null as SourceBuffer | null,
        manifest: null as SourceManifest | null,
        videoFrags: [] as FragMeta[],
        audioFrags: [] as FragMeta[],
        hasAudio: false,
        loadedSegments: new Set<number>(),
        // 账本记已加载、但 SB 实际未覆盖的脱节段：已回补过一次，避免被丢段无限重拉空转。
        retrySegments: new Set<number>(),
        // 音频段拉取/追加失败（非 seek 取消）的段号：供诊断与后续补偿，视频泵仍以视频账本为准。
        audioMissing: new Set<number>(),
        // 在途段号：已选中但尚未追加入账本，防止并发催泵把同一片重复拉取。
        inFlight: new Set<number>(),
        nextFrag: 0,
        pendingSeekSec: 0,
        pumpQueued: false,
        seekToken: 0,
        failCount: 0,
        segmentMode: false,
        ended: false,
        needDropBuffers: false,
    }

    // --- 适配器私有编排 ------------------------------------------------------

    function fragIndexForTime(sec: number): number {
        if (!state.manifest || state.manifest.segments.length === 0) return 0
        const segs = state.manifest.segments
        for (let i = 0; i < segs.length; i++) {
            if (sec < segs[i].endSec) return i
        }
        return segs.length - 1
    }

    function isTimeBuffered(sec: number): boolean {
        const b = ctx.video.buffered
        for (let i = 0; i < b.length; i++) {
            // 起点容差只留亚秒级浮点抖动（0.05s）；容差过大会把缓冲起点之前的空档误判成已缓冲，
            // 导致回拖到前段缺口时走“已缓冲”分支、不重建回补而卡 waiting。
            if (sec >= b.start(i) - 0.05 && sec <= b.end(i) - 0.1) return true
        }
        return false
    }

    /** 段级判定：该段时间区间是否与任一已缓冲区间相交（脱节修正是段粒度，不用播放头单点）。 */
    function isSegmentBuffered(seg: { startSec: number; endSec: number }): boolean {
        const b = ctx.video.buffered
        for (let i = 0; i < b.length; i++) {
            if (b.start(i) <= seg.endSec && b.end(i) >= seg.startSec) return true
        }
        return false
    }

    /** 续播分片已入缓冲后，把播放头定位到续播点；未覆盖前保持等待，避免过早 seek 被重置。 */
    function maybeApplyPendingSeek(): void {
        if (ctx.destroyed || state.pendingSeekSec <= 0) return
        if (isTimeBuffered(state.pendingSeekSec)) {
            try {
                ctx.video.currentTime = state.pendingSeekSec
            } catch {
                // ignore
            }
            state.pendingSeekSec = 0
            return
        }
        // 段表 StartSec 与段内首帧实际 DTS 存在亚秒级偏差：目标段已入缓冲，但首帧实际位置晚于锚点。
        // 先在 ±2s 内对齐到该缓冲区间起点（最近关键帧），避免停在首帧之前的空档里一直卡 seeking。
        const b = ctx.video.buffered
        for (let i = 0; i < b.length; i++) {
            const start = b.start(i)
            if (start >= state.pendingSeekSec - 0.5 && start <= state.pendingSeekSec + 2) {
                try {
                    ctx.video.currentTime = start
                } catch {
                    // ignore
                }
                state.pendingSeekSec = 0
                return
            }
        }
        // 兜底：目标段一时补不回来（前段被淘汰或片段被复合阶段丢弃），后面已有可播区间时，
        // 对齐到不早于目标点的最近关键帧先播起来；否则头悬在空档里会永久卡 seeking。
        let bestIdx = -1
        let bestDist = Infinity
        for (let i = 0; i < b.length; i++) {
            const start = b.start(i)
            if (start < state.pendingSeekSec - 0.05) continue // 不回跳到已淘汰的前段
            const d = start - state.pendingSeekSec
            if (d < bestDist) {
                bestDist = d
                bestIdx = i
            }
        }
        if (bestIdx >= 0) {
            try {
                ctx.video.currentTime = b.start(bestIdx)
            } catch {
                // ignore
            }
            state.pendingSeekSec = 0
        }
    }

    function pickVideoMime(msCtor: typeof MediaSource): string {
        const codec = (ctx.stream.codec || '').toLowerCase()
        const parts: string[] = []
        if (codec.includes('hevc') || codec.includes('h265') || codec.includes('hvc') || codec.includes('bytevc1')) {
            parts.push('hvc1.1.6.L120.90', 'hev1.1.6.L120.90')
        }
        if (codec.includes('h264') || codec.includes('avc')) parts.push('avc1.640028')
        if (parts.length === 0) parts.push('hvc1.1.6.L120.90', 'avc1.640028')
        for (const v of parts) {
            try {
                if (msCtor.isTypeSupported(`video/mp4; codecs="${v}"`)) return `video/mp4; codecs="${v}"`
            } catch {
                /* ignore */
            }
        }
        return ''
    }

    function pickAudioMime(msCtor: typeof MediaSource): string {
        const cand = 'audio/mp4; codecs="mp4a.40.2"'
        try {
            if (msCtor.isTypeSupported(cand)) return cand
        } catch {
            /* ignore */
        }
        return ''
    }

    /** 整条流回退用的合并 SB mime（视频 + 音频写在同一包内）。 */
    function pickCombinedMime(msCtor: typeof MediaSource): string {
        const video = pickVideoMime(msCtor)
        if (!video) return ''
        const codec = video.replace(/^video\/mp4; codecs="/, '').replace(/"$/, '')
        const combined = `video/mp4; codecs="${codec},mp4a.40.2"`
        try {
            if (msCtor.isTypeSupported(combined)) return combined
        } catch {
            /* ignore */
        }
        return video
    }

    async function appendToBuffer(sb: SourceBuffer | null, data: Uint8Array): Promise<void> {
        if (ctx.destroyed || !sb || !state.mediaSource || state.mediaSource.readyState !== 'open') return
        await ctx.appendBytes(sb, data)
    }

    async function appendLegacy(data: Uint8Array): Promise<void> {
        if (ctx.destroyed || !state.legacySb || !state.mediaSource || state.mediaSource.readyState !== 'open') return
        await ctx.appendBytes(state.legacySb, data)
    }

    async function evictOldBuffers(curTime: number): Promise<void> {
        const cutoff = curTime - 35
        if (cutoff <= 2) return
        for (const sb of [state.videoSb, state.audioSb]) {
            if (!sb || ctx.destroyed || !state.mediaSource || state.mediaSource.readyState !== 'open') continue
            if (sb.buffered.length > 0 && sb.buffered.start(0) < cutoff - 5) {
                if (sb.updating) await waitUpdateEnd(sb)
                if (ctx.destroyed) return
                try {
                    sb.remove(0, cutoff)
                    await waitUpdateEnd(sb)
                } catch {
                    // ignore
                }
            }
        }
        if (state.manifest) {
            for (const idx of state.loadedSegments) {
                if (state.manifest.segments[idx].endSec < cutoff) {
                    state.loadedSegments.delete(idx)
                }
            }
        }
    }

    /** 清掉双轨 SB 里已缓冲的媒体帧（保留常驻 init 段）。回跳重建用。 */
    async function dropBuffers(): Promise<void> {
        for (const sb of [state.videoSb, state.audioSb]) {
            if (!sb || sb.buffered.length === 0) continue
            if (sb.updating) await waitUpdateEnd(sb)
            if (ctx.destroyed) return
            try {
                const end = sb.buffered.end(sb.buffered.length - 1)
                sb.remove(0, end)
                await waitUpdateEnd(sb)
            } catch {
                // ignore
            }
        }
    }

    /**
     * 取同段音频追加到 audioSb。返回字节数；seek 取消 / 销毁视为过期返回 -1，
     * 真实失败返回 0 并记入 audioMissing（不再静默吞掉）。
     */
    async function appendAudioFrag(segIdx: number, token: number): Promise<number> {
        if (!state.audioSb || !state.hasAudio) return 0
        try {
            const ab = await sourceProvider.fetchFrag('audio', segIdx)
            if (ctx.destroyed || token !== state.seekToken) return -1
            await appendToBuffer(state.audioSb, ab)
            if (!ctx.destroyed && token === state.seekToken) {
                state.audioMissing.delete(segIdx)
                return ab.byteLength
            }
            return -1
        } catch (e) {
            if (ctx.destroyed || token !== state.seekToken || (e as Error)?.name === 'AbortError') return -1
            // 404 = 该段内无音频样本（后端 empty segment），属合法空段，不计缺失、不补偿。
            const http404 = /HTTP 404/.test((e as Error)?.message || '')
            if (!http404) {
                state.audioMissing.add(segIdx)
                console.log(`[proxy-audio-missing] seg=${segIdx} audio fetch/append failed: ${(e as Error)?.message || e}`)
            }
            return 0
        }
    }

    /** 取第 segIdx 个双轨分片（视频 + 同段音频）追加到对应 SB；token 不符则丢弃结果。 */
    async function appendFrag(segIdx: number, token: number): Promise<void> {
        if (!state.manifest || !state.videoSb) return
        state.inFlight.add(segIdx)
        try {
            const seg = state.manifest.segments[segIdx]
            const buf = await sourceProvider.fetchFrag('video', segIdx)
            if (ctx.destroyed || token !== state.seekToken) return
            const before = sbRange(state.videoSb)
            await appendToBuffer(state.videoSb, buf)
            if (ctx.destroyed || token !== state.seekToken) {
                console.log(`[proxy-drop] video seg=${segIdx} stale token=${token} cur=${state.seekToken} destroyed=${ctx.destroyed}`)
                return
            }

            // 同段音频：段内可能无音频样本（后端返回 404），容忍失败，不阻断视频泵。
            // 首次失败（非 seek 取消）补偿一次，吸收快速回拖时在途音频被 abort 后的漏追。
            let aBytes = await appendAudioFrag(segIdx, token)
            if (aBytes === 0 && !ctx.destroyed && token === state.seekToken) {
                aBytes = await appendAudioFrag(segIdx, token)
            }

            const after = sbRange(state.videoSb)
            const vErr = ctx.video.error
            // 【临时诊断】回跳补片：序号 / 段时间区间 / 双轨字节 / 追加前后 SB 区间 / 视频 error / 已加载集合。
            console.log(`[proxy-append] seg=${segIdx} [${seg.startSec.toFixed(2)}~${seg.endSec.toFixed(2)}] vBytes=${buf.byteLength} aBytes=${aBytes} before=${JSON.stringify(before)} after=${JSON.stringify(after)} videoError=${vErr ? `${vErr.code}:${vErr.message}` : 'null'} loaded=[${[...state.loadedSegments].join(',')}]`)
            state.loadedSegments.add(segIdx)
            state.retrySegments.delete(segIdx)
            state.nextFrag = segIdx + 1
            maybeApplyPendingSeek()
        } finally {
            state.inFlight.delete(segIdx)
        }
    }

    function sbRange(sb: SourceBuffer | null): [number, number][] {
        if (!sb) return []
        const out: [number, number][] = []
        for (let i = 0; i < sb.buffered.length; i++) out.push([+sb.buffered.start(i).toFixed(2), +sb.buffered.end(i).toFixed(2)])
        return out
    }

    function schedulePump(): void {
        if (ctx.destroyed) return
        if (ctx.pumping) {
            state.pumpQueued = true
            return
        }
        void segmentPump()
    }

    async function segmentPump(): Promise<void> {
        if (ctx.pumping || ctx.destroyed || !state.manifest) return
        ctx.pumping = true
        try {
            // EoS 之后若因 seek 续播需要再追加，先解除 endOfStream 状态。
            // 注意 EoS 后 readyState 是 'ended' 而非 'open'，不能据此跳过解除，否则 SB 不再接收追加。
            if (state.ended && state.mediaSource) {
                try {
                    ; (state.mediaSource as unknown as { removeEndOfStream(): void }).removeEndOfStream()
                } catch {
                    /* ignore */
                }
                state.ended = false
            }
            while (!ctx.destroyed) {
                state.pumpQueued = false
                const token = state.seekToken
                const segs = state.manifest.segments
                const curTime = ctx.video.currentTime

                // 回跳重建：先清掉旧的视频缓冲，再从目标段顺序追加，避免在高序号缓冲上前插低序号片。
                if (state.needDropBuffers) {
                    state.needDropBuffers = false
                    await dropBuffers()
                    // drop 期间发生了新 seek：本泵已过期，退出并由 finally 重启干净新泵，避免旧状态空转。
                    if (ctx.destroyed || token !== state.seekToken) break
                }

                let segIdx = state.nextFrag
                const curSeg = fragIndexForTime(curTime)
                const curCovered = isTimeBuffered(curTime)
                const curSegRange = segs[curSeg]
                // 账本记了已加载、但 SB 连该段区间都没有交集：片段被复合阶段丢弃，账本与缓冲脱节。
                // 段粒度判定（而非播放头单点），避免起播时播放头略早于首帧 DTS 误删首段账本。
                if (state.loadedSegments.has(curSeg) && curSegRange && !isSegmentBuffered(curSegRange)) {
                    state.loadedSegments.delete(curSeg)
                }
                // 播放头所在段既不在缓冲、账本也缺：回跳或定位错位发生过。此时从播放头段重新起补，
                // 不能让残留的旧 nextFrag 把泵带到远处后段，否则前方留洞、元素交集为空而卡 waiting。
                if (!curCovered && !state.loadedSegments.has(curSeg)) {
                    segIdx = curSeg
                } else {
                    while (segIdx < segs.length && (state.loadedSegments.has(segIdx) || state.inFlight.has(segIdx))) {
                        segIdx++
                    }
                }
                state.nextFrag = segIdx

                if (segIdx >= segs.length) {
                    if (curCovered) {
                        // 只有播放头当前位置确实可播、且已一路补到结尾，才结束流。
                        // 快速回跳后账本被清、中间可能存在跳过的缺口：此时若误 endOfStream，
                        // SB 不再接收追加，缺口永远补不上，元素卡在 waiting。有缺口就先不 EoS，
                        // 退出循环，由 waiting/stalled 或 timeupdate 催泵后重定位补洞。
                        if (
                            state.mediaSource &&
                            state.mediaSource.readyState === 'open' &&
                            !state.videoSb?.updating &&
                            !state.audioSb?.updating
                        ) {
                            try {
                                state.mediaSource.endOfStream()
                            } catch {
                                // ignore
                            }
                        }
                        state.ended = true
                    } else if (curSeg < segs.length && !state.retrySegments.has(curSeg)) {
                        // 账本走完但播放头仍有洞：回退当前段重补一次；已重补过仍脱节就不再空转，
                        // 交给 pendingSeek 对齐兜底或槽轮换，避免被丢段无限重拉。
                        state.retrySegments.add(curSeg)
                        segIdx = curSeg
                        state.nextFrag = segIdx
                    }
                    if (segIdx >= segs.length) break
                }

                const seg = segs[segIdx]
                // 前向已缓冲 >=22s 即暂停预取，等 timeupdate 催补。
                if (seg.startSec > curTime + 22 && isTimeBuffered(curTime)) {
                    break
                }

                await evictOldBuffers(curTime)
                if (ctx.destroyed || token !== state.seekToken) break

                try {
                    await appendFrag(segIdx, token)
                    state.failCount = 0
                } catch (e) {
                    if (ctx.destroyed || token !== state.seekToken || (e as Error)?.name === 'AbortError') {
                        break
                    }
                    state.failCount++
                    if (state.failCount < MAX_SEGMENT_RETRIES) {
                        await sleep(RETRY_BACKOFF_MS * state.failCount)
                        if (ctx.destroyed || token !== state.seekToken) break
                        continue
                    }
                    const fatal = e instanceof Error ? e : new Error(String(e))
                    ctx.fatal(fatal)
                    break
                }

                // 只有播放头当前位置已被缓冲，才允许因前缓冲充足而暂停预取；
                // 当前点还在空档里时不能退出，否则泵停在后段、前段缺口永远没人补。
                if (!state.pumpQueued && isTimeBuffered(curTime) && seg.endSec > curTime + 22) {
                    break
                }
            }
        } finally {
            ctx.pumping = false
            if (state.pumpQueued && !ctx.destroyed) {
                schedulePump()
            }
        }
    }

    function handleSeeking(): void {
        if (ctx.destroyed) return
        if (!state.segmentMode) return
        const target = ctx.video.currentTime
        const targetSeg = fragIndexForTime(target)
        const seg = state.manifest?.segments[targetSeg]
        const bufferedHere = isTimeBuffered(target)
        console.log(`[proxy-seek] target=${target.toFixed(2)} targetSeg=${targetSeg} buffered=${bufferedHere} loadedHas=${state.loadedSegments.has(targetSeg)} loaded=[${[...state.loadedSegments].join(',')}] nextFrag=${state.nextFrag}`)
        if (bufferedHere && state.loadedSegments.has(targetSeg)) {
            state.pendingSeekSec = 0
            schedulePump()
            return
        }
        // 跳到未缓冲区间：取消在途分片，从目标分片续播。
        state.seekToken++
        ctx.abortCtrl.abort()
        ctx.abortCtrl = new AbortController()
        state.failCount = 0
        // 上一次播完的 EoS 状态不能带到回跳续播，否则 SB 不再接收追加。
        state.ended = false
        // 回跳重拉：清空段账本，避免字节已淘汰的残留记录让泵误跳缺口段；泵从目标段连续补。
        state.loadedSegments.clear()
        state.retrySegments.clear()
        state.audioMissing.clear()
        state.inFlight.clear()
        state.needDropBuffers = true
        state.nextFrag = targetSeg
        // 锚定到目标段关键帧起点：MSE 只能从关键帧起解码，回退到本段首关键帧，而不是停在
        // 段表时间与段内首帧实际 DTS 之间的空档；段缓冲到位后由 maybeApplyPendingSeek 定位过去。
        state.pendingSeekSec = seg ? seg.startSec : 0
        schedulePump()
    }

    async function streamPump(): Promise<void> {
        if (ctx.pumping || ctx.destroyed) return
        ctx.pumping = true
        try {
            const reader = (await sourceProvider.fetchStream()).getReader()
            while (!ctx.destroyed) {
                const { done, value } = await reader.read()
                if (ctx.destroyed) return
                if (done) break
                if (!value || value.byteLength === 0) continue
                await appendLegacy(value)
            }
            if (!ctx.destroyed && state.mediaSource?.readyState === 'open') {
                try {
                    state.mediaSource.endOfStream()
                } catch {
                    /* ignore */
                }
            }
        } catch (e) {
            if (!ctx.destroyed && (e as Error)?.name !== 'AbortError') {
                const err = e instanceof Error ? e : new Error(String(e))
                ctx.fatal(err)
            }
        } finally {
            ctx.pumping = false
        }
    }

    // --- EngineAdapter ------------------------------------------------------

    async function start(startSeconds = 0): Promise<void> {
        if (!sourceProvider.canAttempt(ctx.stream)) {
            throw new MseSessionUnsupportedError(`Stream ineligible for ${sourceProvider.mode} MSE`, sourceProvider.mode)
        }

        const raw = await sourceProvider.fetchManifest()

        const ms = new MediaSource()
        state.mediaSource = ms
        state.objectUrl = URL.createObjectURL(ms)
        ctx.video.src = state.objectUrl
        ctx.video.load()
        await ctx.waitForSourceOpen(ms)
        if (ctx.destroyed || ms.readyState !== 'open') return

        // 无分片表：整条 fMP4 reader 合并 SB 回退。
        if (raw.streaming || !raw.video || raw.video.fragments.length === 0) {
            state.segmentMode = false
            const mime = pickCombinedMime(MediaSource)
            if (!mime) throw new MseSessionUnsupportedError(`MSE does not support ${sourceProvider.mode} stream codecs`, sourceProvider.mode)
            state.legacySb = ms.addSourceBuffer(mime)
            ctx.video.addEventListener('seeking', onSeekingBound)
            ctx.bridgeVideoEvents()
            await streamPump()
            return
        }

        state.segmentMode = true
        state.videoFrags = raw.video.fragments
        state.audioFrags = raw.audio?.fragments || []
        state.hasAudio = state.audioFrags.length > 0

        const videoMime = pickVideoMime(MediaSource)
        if (!videoMime) throw new MseSessionUnsupportedError(`MSE does not support ${sourceProvider.mode} video codec`, sourceProvider.mode)
        state.videoSb = ms.addSourceBuffer(videoMime)
        // 【临时诊断】SourceBuffer 追加被拒/解码失败时回调 error；waitUpdateEnd 原先把该信号吞掉了。
        state.videoSb.addEventListener('error', () => {
            const e = ctx.video.error
            console.log(`[proxy-sb-error] video SourceBuffer error; videoError=${e ? `${e.code}:${e.message}` : 'null'}`)
        })

        if (state.hasAudio) {
            const audioMime = pickAudioMime(MediaSource)
            if (audioMime) {
                state.audioSb = ms.addSourceBuffer(audioMime)
                state.audioSb.addEventListener('error', () => {
                    const e = ctx.video.error
                    console.log(`[proxy-sb-error] audio SourceBuffer error; videoError=${e ? `${e.code}:${e.message}` : 'null'}`)
                })
            }
        }

        if (raw.duration_sec && raw.duration_sec > 0) {
            try {
                ms.duration = raw.duration_sec
            } catch {
                // ignore if browser defers duration
            }
        }

        state.manifest = {
            durationSec: raw.duration_sec ?? 0,
            segments: state.videoFrags.map((f) => ({
                index: f.index,
                startSec: f.start_sec,
                endSec: f.end_sec,
            })),
        }

        // 双轨 init 段。
        const videoInit = await sourceProvider.fetchInit('video')
        await appendToBuffer(state.videoSb, videoInit)
        if (ctx.destroyed) return
        if (state.audioSb) {
            try {
                const audioInit = await sourceProvider.fetchInit('audio')
                await appendToBuffer(state.audioSb, audioInit)
            } catch {
                state.audioSb = null
            }
        }
        if (ctx.destroyed) return

        // 音频随视频同段追加（appendFrag 内双轨），不在此整路预拉。

        // 续播位置先记下来：等续播分片追加进缓冲后再定位，避免缓冲为空时过早 seek 被重置回 0。
        const startAt =
            startSeconds > 1 && state.manifest.durationSec > 2 && startSeconds < state.manifest.durationSec - 2
                ? startSeconds
                : 0
        state.nextFrag = fragIndexForTime(startAt)
        state.pendingSeekSec = startAt

        ctx.video.addEventListener('timeupdate', onTimeUpdateBound)
        ctx.video.addEventListener('seeking', onSeekingBound)
        ctx.video.addEventListener('waiting', onWaitBound)
        ctx.video.addEventListener('stalled', onWaitBound)
        ctx.bridgeVideoEvents()
        schedulePump()
    }

    /** 阶段一：只读一次的元数据（来自服务端双轨清单）。 */
    async function loadManifest(): Promise<PlayerManifest> {
        return {
            durationSec: state.manifest?.durationSec ?? 0,
            fragmentCount: state.manifest?.segments.length ?? 0,
            encrypted: ctx.stream.protected,
            hasAudio: state.hasAudio,
            videoCodec: ctx.stream.codec || '',
            segments: state.manifest?.segments ?? [],
        }
    }

    /** 阶段二：init 段已在 MSE 挂接流程内追加，这里保持幂等空操作。 */
    async function appendInit(): Promise<void> {
        // no-op：双轨 init 由 start 在 SB 就绪后一次性追加
    }

    /** 阶段三：取第 index 个视频分片并追加到 videoSb。 */
    async function fetchFragment(index: number): Promise<PlayerFragment> {
        if (!state.manifest) throw new Error('proxy manifest not loaded yet')
        await appendFrag(index, state.seekToken)
        const frag = state.videoFrags[index]
        return {
            index,
            startSec: frag?.start_sec ?? 0,
            endSec: frag?.end_sec ?? 0,
            bytes: new Uint8Array(0),
        }
    }

    /**
     * 引擎内 Blob 兜底桩（暂不启用）：proxy 的解密在后端完成，前端拿不到整集明文，
     * 无法像 direct 那样本地全量解密成干净 MP4 Blob。留待后续（例如后端一次性导出整集清 MP4）。
     * 当前不挂到返回对象；上层不再提供旧代理降级，失败直接上报错误。
     */
    async function fallbackToBlob(): Promise<void> {
        throw new MseSessionUnsupportedError('proxy engine-internal Blob fallback is not implemented yet', sourceProvider.mode)
    }

    function cleanup(): void {
        state.seekToken++
        ctx.video.removeEventListener('timeupdate', onTimeUpdateBound)
        ctx.video.removeEventListener('seeking', onSeekingBound)
        ctx.video.removeEventListener('waiting', onWaitBound)
        ctx.video.removeEventListener('stalled', onWaitBound)
        if (state.mediaSource && state.mediaSource.readyState === 'open') {
            try {
                state.mediaSource.endOfStream()
            } catch {
                // ignore
            }
        }
        if (state.objectUrl) {
            URL.revokeObjectURL(state.objectUrl)
            state.objectUrl = ''
        }
        try {
            ctx.video.removeAttribute('src')
        } catch {
            // ignore
        }
        state.mediaSource = null
        state.videoSb = null
        state.audioSb = null
        state.legacySb = null
        state.manifest = null
        state.videoFrags = []
        state.audioFrags = []
        state.loadedSegments.clear()
        state.retrySegments.clear()
        state.audioMissing.clear()
        state.inFlight.clear()
        state.nextFrag = 0
        state.pendingSeekSec = 0
        state.failCount = 0
    }

    const onTimeUpdateBound = () => schedulePump()
    const onSeekingBound = () => handleSeeking()
    // 卡在 waiting/stalled 时播放头不动，不会触发 timeupdate；若只靠 timeupdate 催泵，
    // 泵退出后空缺段永远无人补。这里由饥饿事件直接催一次泵，重定位补齐缺口。
    const onWaitBound = () => schedulePump()

        // 【临时诊断】外露闭包状态，供 CDP 回跳排查读取（多槽数组，按 video 元素匹配）。
        const diagW = window as unknown as { __proxyStates?: Array<{ video: HTMLVideoElement; state: typeof state; ctx: { pumping: boolean; destroyed: boolean; aborted: boolean } }> }
        diagW.__proxyStates = diagW.__proxyStates || []
        diagW.__proxyStates.push({ video: ctx.video, state, ctx: {
            get pumping() { return ctx.pumping },
            get destroyed() { return ctx.destroyed },
            get aborted() { return ctx.abortCtrl.signal.aborted },
        } })

    return {
        mode: sourceProvider.mode,
        isBlobMode: false,
        start,
        //loadManifest,
        //appendInit,
        //fetchFragment,
        // 【暂不启用】proxy 引擎内 Blob 兜底尚未实现，注释掉以跳过降级链第一级，直接走原生直喂。
        // fallbackToBlob,
        cleanup,
    }
}