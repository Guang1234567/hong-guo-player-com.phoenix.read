import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import { createCencDecryptor, type CencDecryptor } from './aesCtr'
import {
    buildInitSegment,
    buildMediaSegment,
    locateMoovBox,
    parseMoov,
    stripCencFromMp4,
    type GopSegment,
    type ParsedMp4,
} from './cencMp4'
import {
    type SessionContext,
    waitUpdateEnd,
} from './playerSession'

import {
    getStandardMediaSource,
    MAX_FULL_BLOB_BYTES,
    MAX_SEGMENT_RETRIES,
    RETRY_BACKOFF_MS,
    sleep,
    type MediaSourceCtorLike,
    type EngineAdapter,
    type PlayerFragment,
    type PlayerManifest,
} from './playerSource'


// --- direct 适配器：CDN Range + 本地 CENC 解密 -----------------------------

// --- 错误类型（保留 class：instanceof 判断依赖原型链） -----------------------

export class DirectPlaybackUnsupportedError extends Error {
    constructor(message: string) {
        super(message)
        this.name = 'DirectPlaybackUnsupportedError'
    }
}

/** fetchFrag 返回的双轨分片字节；proxy 单轨时 audio 为 null。 */
export interface DirectSegmentBytes {
    video: Uint8Array
    audio: Uint8Array | null
}

/** 【临时诊断】单片分段耗时记录：定位直连 MSE 饥饿瓶颈用，复测后移除。 */
interface ProfRec {
    segIdx: number
    startSec: number
    endSec: number
    rangeMs: number
    vDecryptMs: number
    aDecryptMs: number
    muxMs: number
    vAppendMs: number
    aAppendMs: number
    totalMs: number
    vBytes: number
    aBytes: number
    aheadBefore: number | null
    token: number
}

/** 直连 CENC 资格判定：有直连 URL、编码可播、非独立音轨。 */
export function canAttemptDirect(stream: StreamOption): boolean {
    if (!stream.direct_url) return false
    // Private App codec (bytevc2) has no decoder in the browser MSE either
    if (isUnsupportedCodec(stream.codec)) return false
    // Separate-audio DASH titles cannot be remuxed from a single MP4 URL
    if (stream.has_separate_audio) return false
    return true
}

/**
 * 直连 CDN 适配器工厂：双 SourceBuffer、22s 滑动窗口 + 35s 前缓冲淘汰、主备 CDN 轮换 +
 * 退避重试、pendingSeek 延迟定位、seekToken 取消在途；另提供整条下载解密的 Blob 兜底。
 * 解密器、当前命中 URL、分片序号等状态收进闭包自管。
 */
export function createDirectAdapter(ctx: SessionContext): EngineAdapter {
    const stream = ctx.stream

    const state = {
        decryptor: null as CencDecryptor | null,
        activeUrl: '',
        seqNum: 1,
        mediaSource: null as MediaSource | null,
        objectUrl: '',
        usingSrcObject: false,
        manifest: null as ParsedMp4 | null,
        videoSb: null as SourceBuffer | null,
        audioSb: null as SourceBuffer | null,
        loadedSegments: new Set<number>(),
        nextFrag: 0,
        pendingSeekSec: 0,
        pumpQueued: false,
        seekToken: 0,
        failCount: 0,
        usingBlobMode: false,
    }

    // 【临时诊断】单片分段耗时采样，挂到 window.__prof 供 CDP 读取，复测后移除。
    const prof: ProfRec[] = []
        ; (window as unknown as { __prof?: ProfRec[] }).__prof = prof

    // --- 获取方法（↔ ServeMSE*） -------------------------------------------

    /** ↔ ServeMSEManifest：拉首部 moov 并解析样本表（track / GOP / 字节区间）。 */
    async function fetchManifest(): Promise<ParsedMp4> {
        let moovBytes: Uint8Array | null = null
        let moovOffsetInBuf = 0
        let moovSize = 0
        let lastErr: unknown = null

        for (const url of candidateUrls()) {
            try {
                const prefixRes = await fetchRange(url, 0, 524287)
                const prefix = prefixRes.data
                const loc = locateMoovBox(prefix)
                if (!loc) {
                    throw new DirectPlaybackUnsupportedError('moov atom not at file start')
                }
                if (loc.start + loc.size <= prefix.byteLength) {
                    moovBytes = prefix
                    moovOffsetInBuf = loc.start
                    moovSize = loc.size
                } else {
                    const restRes = await fetchRange(url, prefix.byteLength, loc.start + loc.size - 1)
                    const rest = restRes.data
                    const combined = new Uint8Array(prefix.byteLength + rest.byteLength)
                    combined.set(prefix, 0)
                    combined.set(rest, prefix.byteLength)
                    moovBytes = combined
                    moovOffsetInBuf = loc.start
                    moovSize = loc.size
                }
                state.activeUrl = url
                break
            } catch (e) {
                lastErr = e
            }
        }

        if (!moovBytes || !state.activeUrl) {
            throw lastErr instanceof Error ? lastErr : new DirectPlaybackUnsupportedError('Failed to fetch moov from CDN')
        }

        const parsed = parseMoov(moovBytes, moovOffsetInBuf, moovSize)
        if (!parsed.videoTrack || parsed.segments.length === 0) {
            throw new DirectPlaybackUnsupportedError('No playable video track parsed')
        }
        return parsed
    }

    /** ↔ ServeMSEInit：由解析轨构造本地初始化段（ftyp+moov 清理版）。 */
    function fetchInit(parsed: ParsedMp4): DirectSegmentBytes {
        const video = buildInitSegment(parsed.videoTrack!)
        const audio = parsed.audioTrack ? buildInitSegment(parsed.audioTrack) : null
        return { video, audio }
    }

    /** ↔ ServeMSEFrag：Range 取 GOP、本地解密、重封装为 fMP4 双轨分片。 */
    async function fetchFrag(seg: GopSegment, parsed: ParsedMp4, rec: ProfRec): Promise<DirectSegmentBytes> {
        if (seg.maxByte < seg.minByte) {
            return { video: new Uint8Array(0), audio: null }
        }

        console.log(`[range] seg#${rec.segIdx} 请求 Range bytes=${seg.minByte}-${seg.maxByte}`)
        let t0 = performance.now()
        const range = await fetchRange(state.activeUrl, seg.minByte, seg.maxByte)
        rec.rangeMs = performance.now() - t0
        console.log(`[range] seg#${rec.segIdx} 完成 ${range.data.length} 字节, 耗时 ${rec.rangeMs.toFixed(1)} ms`)
        const rawRange = range.data
        const baseStart = range.start

        const vTrack = parsed.videoTrack!
        const vSamples = vTrack.samples.slice(seg.videoStart, seg.videoEnd)
        const vPayloads: Uint8Array[] = new Array(vSamples.length)
        t0 = performance.now()
        for (let i = 0; i < vSamples.length; i++) {
            const s = vSamples[i]
            const slice = sliceSample(rawRange, baseStart, s.offset, s.size)
            vPayloads[i] =
                vTrack.encrypted && state.decryptor && s.iv
                    ? await state.decryptor.decrypt(slice, s.iv, s.subsamples)
                    : slice
        }
        rec.vDecryptMs = performance.now() - t0

        t0 = performance.now()
        const video = buildMediaSegment(vTrack.id, state.seqNum++, vSamples, vPayloads)
        rec.muxMs = performance.now() - t0

        let audio: Uint8Array | null = null
        if (parsed.audioTrack && seg.audioEnd > seg.audioStart) {
            const aTrack = parsed.audioTrack
            const aSamples = aTrack.samples.slice(seg.audioStart, seg.audioEnd)
            const aPayloads: Uint8Array[] = new Array(aSamples.length)
            t0 = performance.now()
            for (let i = 0; i < aSamples.length; i++) {
                const s = aSamples[i]
                const slice = sliceSample(rawRange, baseStart, s.offset, s.size)
                aPayloads[i] =
                    aTrack.encrypted && state.decryptor && s.iv
                        ? await state.decryptor.decrypt(slice, s.iv, s.subsamples)
                        : slice
            }
            rec.aDecryptMs = performance.now() - t0
            t0 = performance.now()
            audio = buildMediaSegment(aTrack.id, state.seqNum++, aSamples, aPayloads)
            rec.muxMs += performance.now() - t0
        }
        rec.vBytes = video.byteLength
        rec.aBytes = audio ? audio.byteLength : 0

        return { video, audio }
    }

    /** ↔ ServeMSEStream：整条下载 + 原地解密 + 去加密盒，供原生 <video> Blob 兜底播放。 */
    async function fetchStream(): Promise<{ bytes: Uint8Array<ArrayBuffer>; parsed: ParsedMp4 }> {
        if (stream.size && stream.size > MAX_FULL_BLOB_BYTES) {
            throw new DirectPlaybackUnsupportedError('Episode file too large for full Blob decryption')
        }

        let rawMp4: Uint8Array | null = null
        let lastErr: unknown = null

        for (const url of candidateUrls()) {
            try {
                const resp = await fetch(url, { signal: ctx.signal })
                if (!resp.ok) {
                    throw new Error(`CDN HTTP ${resp.status}`)
                }
                const cl = Number(resp.headers.get('content-length') || 0)
                if (cl > MAX_FULL_BLOB_BYTES) {
                    throw new DirectPlaybackUnsupportedError('Episode file exceeds Blob size limit')
                }
                rawMp4 = new Uint8Array(await resp.arrayBuffer())
                state.activeUrl = url
                break
            } catch (e) {
                lastErr = e
            }
        }

        if (!rawMp4) {
            throw lastErr instanceof Error ? lastErr : new DirectPlaybackUnsupportedError('Failed to download MP4 from CDN')
        }

        const loc = locateMoovBox(rawMp4)
        if (!loc || loc.start + loc.size > rawMp4.byteLength) {
            throw new DirectPlaybackUnsupportedError('Invalid MP4 structure (moov missing)')
        }

        const parsed = parseMoov(rawMp4, loc.start, loc.size)
        if (!parsed.videoTrack) {
            throw new DirectPlaybackUnsupportedError('No video track found in MP4')
        }

        const needsDecrypt = Boolean(parsed.videoTrack.encrypted || parsed.audioTrack?.encrypted)
        if (needsDecrypt) {
            if (!stream.key_hex) {
                throw new DirectPlaybackUnsupportedError('Missing CENC key for encrypted stream')
            }
            if (!state.decryptor) {
                state.decryptor = await createCencDecryptor(stream.key_hex)
            }
            for (const track of [parsed.videoTrack, parsed.audioTrack]) {
                if (!track || !track.encrypted) continue
                for (let i = 0; i < track.samples.length; i++) {
                    const s = track.samples[i]
                    if (!s.iv || s.size <= 0 || s.offset + s.size > rawMp4.byteLength) continue
                    const slice = rawMp4.subarray(s.offset, s.offset + s.size)
                    const plain = await state.decryptor.decrypt(slice, s.iv, s.subsamples)
                    rawMp4.set(plain, s.offset)
                }
            }
        }

        const clearMp4 = stripCencFromMp4(rawMp4, loc.start, loc.size)
        const blobBytes = new Uint8Array(new ArrayBuffer(clearMp4.byteLength))
        blobBytes.set(clearMp4)
        return { bytes: blobBytes, parsed }
    }

    // --- 适配器私有编排 ------------------------------------------------------

    async function startMseMode(
        msInfo: { ctor: MediaSourceCtorLike; isManaged: boolean },
        startSeconds: number,
    ): Promise<void> {
        // 1. 拉首部 moov 并解析样本表（源内完成 Range 取数与候选 URL 回退）
        const parsed = await fetchManifest()
        if (ctx.destroyed) return
        state.manifest = parsed

        // Verify browser MSE / ManagedMediaSource support for the exact video & audio codecs
        const videoMime = pickSupportedMime(msInfo.ctor, parsed.videoTrack!.mimeCodec)
        if (!videoMime) {
            throw new DirectPlaybackUnsupportedError(`MSE does not support video codec: ${parsed.videoTrack!.mimeCodec}`)
        }
        let audioMime = ''
        if (parsed.audioTrack) {
            const cand = `audio/mp4; codecs="${parsed.audioTrack.mimeCodec}"`
            if (msInfo.ctor.isTypeSupported(cand)) {
                audioMime = cand
            } else if (msInfo.ctor.isTypeSupported('audio/mp4; codecs="mp4a.40.2"')) {
                audioMime = 'audio/mp4; codecs="mp4a.40.2"'
            }
        }

        await ensureDecryptorAsync(parsed)
        if (ctx.destroyed) return

        // 2. Attach MediaSource / ManagedMediaSource to <video> and append clean Init Segments
        const ms = new msInfo.ctor()
        state.mediaSource = ms

        if (msInfo.isManaged) {
            // iOS 17.1+ ManagedMediaSource requires disableRemotePlayback = true and srcObject binding
            try {
                ; (ctx.video as HTMLVideoElement & { disableRemotePlayback?: boolean }).disableRemotePlayback = true
            } catch {
                // ignore
            }
            ctx.video.removeAttribute('src')
                ; (ctx.video as HTMLVideoElement & { srcObject: unknown }).srcObject = ms
            state.usingSrcObject = true
        } else {
            state.objectUrl = URL.createObjectURL(ms)
            ctx.video.src = state.objectUrl
            state.usingSrcObject = false
        }
        ctx.video.load()
        await ctx.waitForSourceOpen(ms)
        if (ctx.destroyed || ms.readyState !== 'open') return

        if (parsed.durationSec > 0) {
            try {
                ms.duration = parsed.durationSec
            } catch {
                // ignore if browser defers duration
            }
        }

        state.videoSb = ms.addSourceBuffer(videoMime)
        if (audioMime && parsed.audioTrack) {
            state.audioSb = ms.addSourceBuffer(audioMime)
        }

        const initBytes = fetchInit(parsed)
        await appendToBuffer(state.videoSb, initBytes.video)
        if (state.audioSb && initBytes.audio) {
            await appendToBuffer(state.audioSb, initBytes.audio)
        }
        if (ctx.destroyed) return

        // 续播位置先记下来：等续播 GOP 追加进缓冲后再定位。缓冲为空时过早 seek，
        // 在多轮引擎切换的竞争下会被媒体加载流程重置回 0s，播放头落在续播 GOP 缓冲之外而卡死。
        const startAt = startSeconds > 1 && startSeconds < parsed.durationSec - 2 ? startSeconds : 0
        state.nextFrag = fragIndexForTime(startAt)
        state.pendingSeekSec = startAt

        ctx.video.addEventListener('timeupdate', onTimeUpdateBound)
        ctx.video.addEventListener('seeking', onSeekingBound)
        ctx.bridgeVideoEvents()

        // Kick off first GOP immediately
        schedulePump()
    }

    /**
     * Universal client-side fallback for iOS Safari (<17.1 or ManagedMediaSource rejection),
     * WeChat/WebView, or browsers without MSE HEVC: downloads the complete short-drama MP4 (~3-10MB)
     * directly from upstream CDN, decrypts CENC samples in-place, strips encryption boxes,
     * and feeds a standard clear MP4 Blob URL to native <video>. Zero server traffic.
     */
    async function startFullBlobMode(startSeconds: number): Promise<void> {
        const { bytes: clearMp4, parsed } = await fetchStream()

        const blob = new Blob([clearMp4], { type: 'video/mp4' })
        state.objectUrl = URL.createObjectURL(blob)

        ctx.video.srcObject = null
        state.usingSrcObject = false
        state.usingBlobMode = true
        ctx.video.preload = 'auto'
        ctx.video.src = state.objectUrl
        ctx.video.load()
        ctx.bridgeVideoEvents()

        const startAt = startSeconds > 1 && startSeconds < parsed.durationSec - 2 ? startSeconds : 0
        if (startAt > 0) {
            const seekOnReady = () => {
                ctx.video.removeEventListener('loadedmetadata', seekOnReady)
                if (!ctx.destroyed) {
                    try {
                        ctx.video.currentTime = startAt
                    } catch {
                        // ignore
                    }
                }
            }
            ctx.video.addEventListener('loadedmetadata', seekOnReady)
        }
    }

    function pickSupportedMime(msCtor: MediaSourceCtorLike, codec: string): string {
        const candidates = [`video/mp4; codecs="${codec}"`]
        if (codec.startsWith('hvc1.')) {
            candidates.push('video/mp4; codecs="hvc1.1.6.L120.90"')
            candidates.push(`video/mp4; codecs="${codec.replace('hvc1.', 'hev1.')}"`)
            candidates.push('video/mp4; codecs="hev1.1.6.L120.90"')
        }
        for (const mime of candidates) {
            try {
                if (msCtor.isTypeSupported(mime)) return mime
            } catch {
                // ignore
            }
        }
        return ''
    }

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
            if (sec >= b.start(i) - 0.25 && sec <= b.end(i) - 0.1) return true
        }
        return false
    }

    /** 续播 GOP 已入缓冲后，把播放头定位到续播点；未覆盖前保持等待，避免过早 seek 被重置。 */
    function maybeApplyPendingSeek(): void {
        if (ctx.destroyed || state.pendingSeekSec <= 0) return
        if (!isTimeBuffered(state.pendingSeekSec)) return
        try {
            ctx.video.currentTime = state.pendingSeekSec
        } catch {
            // ignore
        }
        state.pendingSeekSec = 0
    }

    function handleSeeking(): void {
        if (ctx.destroyed || !state.manifest) return
        state.pendingSeekSec = 0
        const target = ctx.video.currentTime
        const targetSeg = fragIndexForTime(target)
        if (isTimeBuffered(target) && state.loadedSegments.has(targetSeg)) {
            schedulePump()
            return
        }
        // Cancel in-flight segment fetch and jump immediately to target GOP!
        state.seekToken++
        ctx.abortCtrl.abort()
        ctx.abortCtrl = new AbortController()
        state.failCount = 0
        state.nextFrag = targetSeg
        schedulePump()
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
            while (!ctx.destroyed) {
                state.pumpQueued = false
                const token = state.seekToken
                const segs = state.manifest.segments
                const curTime = ctx.video.currentTime

                // Find next unloaded segment within 22s lookahead window
                let segIdx = state.nextFrag
                while (segIdx < segs.length && state.loadedSegments.has(segIdx)) {
                    segIdx++
                }
                state.nextFrag = segIdx

                if (segIdx >= segs.length) {
                    // If the final segment is loaded and no gaps remain ahead, signal endOfStream
                    if (state.mediaSource && state.mediaSource.readyState === 'open' && !state.videoSb?.updating && !state.audioSb?.updating) {
                        try {
                            state.mediaSource.endOfStream()
                        } catch {
                            // ignore
                        }
                    }
                    break
                }

                const seg = segs[segIdx]
                // Stop prefetching if we already have >= 22s buffered ahead of playhead
                if (seg.startSec > curTime + 22 && isTimeBuffered(curTime)) {
                    break
                }

                await evictOldBuffers(curTime)
                if (ctx.destroyed || token !== state.seekToken) continue

                try {
                    await appendFrag(segIdx, token)
                    state.failCount = 0
                } catch (e) {
                    if (ctx.destroyed || token !== state.seekToken || (e as Error)?.name === 'AbortError') {
                        continue
                    }
                    state.failCount++
                    // 主备 CDN 交替，缓解单节点限速 / 瞬断
                    rotateActiveUrl()
                    if (state.failCount < MAX_SEGMENT_RETRIES) {
                        await sleep(RETRY_BACKOFF_MS * state.failCount)
                        if (ctx.destroyed || token !== state.seekToken) continue
                        continue
                    }
                    // 连续失败：通知上层降级（本地全量 Blob 解密 → 服务端代理流），避免永久缓冲转圈
                    const fatal = e instanceof Error ? e : new Error(String(e))
                    ctx.fatal(fatal)
                    break
                }

                if (!state.pumpQueued && seg.endSec > ctx.video.currentTime + 22) {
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

    /** 取、解密并重封装第 segIdx 个 GOP，追加到视频/音频 SB；token 不符则丢弃结果。 */
    async function appendFrag(segIdx: number, token: number): Promise<void> {
        if (!state.manifest || !state.videoSb) return
        const seg = state.manifest.segments[segIdx]
        if (seg.maxByte < seg.minByte) {
            state.loadedSegments.add(segIdx)
            return
        }

        // 【临时诊断】追加前的前向缓冲余量。
        const aheadBefore = (() => {
            const ct = ctx.video.currentTime
            for (let i = 0; i < ctx.video.buffered.length; i++) {
                if (ct >= ctx.video.buffered.start(i) - 0.25 && ct <= ctx.video.buffered.end(i)) {
                    return +(ctx.video.buffered.end(i) - ct).toFixed(2)
                }
            }
            return null
        })()
        const rec: ProfRec = {
            segIdx,
            startSec: seg.startSec,
            endSec: seg.endSec,
            rangeMs: 0,
            vDecryptMs: 0,
            aDecryptMs: 0,
            muxMs: 0,
            vAppendMs: 0,
            aAppendMs: 0,
            totalMs: 0,
            vBytes: 0,
            aBytes: 0,
            aheadBefore,
            token,
        }
        const tStart = performance.now()

        const segBytes = await fetchFrag(seg, state.manifest, rec)
        if (ctx.destroyed || token !== state.seekToken) return

        let t0 = performance.now()
        await appendToBuffer(state.videoSb, segBytes.video)
        rec.vAppendMs = performance.now() - t0
        if (ctx.destroyed || token !== state.seekToken) return

        if (state.audioSb && segBytes.audio) {
            t0 = performance.now()
            await appendToBuffer(state.audioSb, segBytes.audio)
            rec.aAppendMs = performance.now() - t0
            if (ctx.destroyed || token !== state.seekToken) return
        }

        rec.totalMs = performance.now() - tStart
        prof.push(rec)

        state.loadedSegments.add(segIdx)
        state.nextFrag = segIdx + 1
        maybeApplyPendingSeek()
    }

    async function appendToBuffer(sb: SourceBuffer | null, data: Uint8Array): Promise<void> {
        if (ctx.destroyed || !sb || !state.mediaSource || state.mediaSource.readyState !== 'open') return
        await ctx.appendBytes(sb, data)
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

    // --- 源内工具 -----------------------------------------------------------

    function candidateUrls(): string[] {
        const candidates = [stream.direct_url!]
        if (stream.backup_url && stream.backup_url !== stream.direct_url) {
            candidates.push(stream.backup_url)
        }
        return candidates
    }

    /** 主备 CDN 交替，缓解单节点限速 / 瞬断。 */
    function rotateActiveUrl(): void {
        const backup = stream.backup_url
        if (backup && backup !== state.activeUrl) {
            state.activeUrl = backup
        } else if (backup) {
            state.activeUrl = stream.direct_url || backup
        }
    }

    /** 创建/复用解密器；加密轨缺密钥时抛错（需要 WebCrypto 初始化，故为异步）。 */
    async function ensureDecryptorAsync(parsed: ParsedMp4): Promise<void> {
        const encrypted = Boolean(parsed.videoTrack?.encrypted || parsed.audioTrack?.encrypted)
        if (encrypted && !stream.key_hex) {
            throw new DirectPlaybackUnsupportedError('Missing CENC key for encrypted stream')
        }
        if (stream.key_hex && !state.decryptor) {
            state.decryptor = await createCencDecryptor(stream.key_hex)
        }
    }

    /** 按实际 Range 起始偏移截取样本；越界直接抛错，避免静默截断出垃圾数据。 */
    function sliceSample(raw: Uint8Array, baseStart: number, offset: number, size: number): Uint8Array {
        const rel = offset - baseStart
        if (rel < 0 || size <= 0 || rel + size > raw.byteLength) {
            throw new Error(`sample out of range: rel=${rel} size=${size} buf=${raw.byteLength}`)
        }
        return raw.subarray(rel, rel + size)
    }

    async function fetchRange(
        url: string,
        start: number,
        end: number,
    ): Promise<{ data: Uint8Array; start: number }> {
        const t0 = performance.now()
        console.log(`[fetchRange] 请求 bytes=${start}-${end}`)
        const resp = await fetch(url, {
            headers: { Range: `bytes=${start}-${end}` },
            signal: ctx.signal,
        })
        if (resp.status === 416) throw new Error('CDN Range unsatisfiable (416)')
        if (!resp.ok) throw new Error(`CDN Range HTTP ${resp.status}`)

        // 校验 Range 是否被真正支持：206 按 Content-Range 对齐；200（网关忽略 Range）只有在
        // 带 Content-Range 或本就从 0 开始时才能对齐，否则样本偏移会整体错位。
        let actualStart = start
        const cr = resp.headers.get('Content-Range') || ''
        const m = /bytes\s+(\d+)-/.exec(cr)
        if (m) {
            actualStart = Number(m[1])
        } else if (resp.status !== 206 && start !== 0) {
            throw new Error('CDN ignored Range request (200 without Content-Range)')
        }
        const data = new Uint8Array(await resp.arrayBuffer())
        console.log(
            `[fetchRange] bytes=${start}-${end} 完成 ${data.length} 字节, HTTP ${resp.status}, 耗时 ${(performance.now() - t0).toFixed(1)} ms`,
        )
        return { data, start: actualStart }
    }

    // --- EngineAdapter ------------------------------------------------------

    async function start(startSeconds = 0): Promise<void> {
        if (!canAttemptDirect(ctx.stream)) {
            throw new DirectPlaybackUnsupportedError('Stream ineligible for direct playback')
        }

        const msCtor = getStandardMediaSource()
        if (msCtor) {
            try {
                await startMseMode({ ctor: msCtor, isManaged: false }, startSeconds)
                return
            } catch (err) {
                if (ctx.destroyed) return
                // Clean up any partial MSE attachment before falling back to native decrypted Blob MP4
                cleanup()
                // If we already failed on missing key, no point retrying via Blob
                if (err instanceof DirectPlaybackUnsupportedError && err.message.includes('Missing CENC key')) {
                    throw err
                }
            }
        }

        if (ctx.destroyed) return
        await startFullBlobMode(startSeconds)
    }

    /** 阶段一：只读一次的元数据（来自本地解析的 moov 样本表）。 */
    async function loadManifest(): Promise<PlayerManifest> {
        if (!state.manifest) throw new Error('direct manifest not parsed yet')
        return {
            durationSec: state.manifest.durationSec,
            fragmentCount: state.manifest.segments.length,
            encrypted: Boolean(state.manifest.videoTrack?.encrypted || state.manifest.audioTrack?.encrypted),
            hasAudio: Boolean(state.manifest.audioTrack),
            videoCodec: state.manifest.videoTrack?.mimeCodec || '',
            segments: state.manifest.segments.map((s) => ({
                index: s.index,
                startSec: s.startSec,
                endSec: s.endSec,
            })),
        }
    }

    /** 阶段二：init 段已在 MSE 挂接流程内追加，这里保持幂等空操作。 */
    async function appendInit(): Promise<void> {
        // no-op：init 段由 startMseMode 在 SB 就绪后一次性追加
    }

    /** 阶段三：取并解密第 index 个 GOP 分片，直接追加到对应 SB。 */
    async function fetchFragment(index: number): Promise<PlayerFragment> {
        if (!state.manifest) throw new Error('direct manifest not parsed yet')
        await appendFrag(index, state.seekToken)
        const seg = state.manifest.segments[index]
        return {
            index,
            startSec: seg?.startSec ?? 0,
            endSec: seg?.endSec ?? 0,
            bytes: new Uint8Array(0),
        }
    }

    /** Switch an active MSE session to full client-side Blob MP4 playback on runtime decode error. */
    async function fallbackToBlob(startSeconds = 0): Promise<void> {
        if (ctx.destroyed || state.usingBlobMode) {
            throw new DirectPlaybackUnsupportedError('Already in Blob mode or destroyed')
        }
        ctx.abortCtrl.abort()
        ctx.abortCtrl = new AbortController()
        cleanup()
        await startFullBlobMode(startSeconds)
    }

    function cleanup(): void {
        state.seekToken++
        ctx.video.removeEventListener('timeupdate', onTimeUpdateBound)
        ctx.video.removeEventListener('seeking', onSeekingBound)
        if (state.mediaSource && state.mediaSource.readyState === 'open') {
            try {
                state.mediaSource.endOfStream()
            } catch {
                // ignore
            }
        }
        if (state.usingSrcObject) {
            try {
                ctx.video.srcObject = null
            } catch {
                // ignore
            }
            state.usingSrcObject = false
        }
        if (state.objectUrl) {
            URL.revokeObjectURL(state.objectUrl)
            state.objectUrl = ''
        }
        state.mediaSource = null
        state.videoSb = null
        state.audioSb = null
        state.manifest = null
        state.loadedSegments.clear()
        state.nextFrag = 0
        state.pendingSeekSec = 0
        state.failCount = 0
    }

    const onTimeUpdateBound = () => schedulePump()
    const onSeekingBound = () => handleSeeking()

    return {
        mode: 'direct',
        get isBlobMode() {
            return state.usingBlobMode
        },
        start,
        // 【临时测试】禁用 direct 第一级全量 Blob 兜底，便于直接暴露 MSE 分段编排缺陷；复测后取消下一行注释恢复
        // fallbackToBlob,
        cleanup,
    }
}
