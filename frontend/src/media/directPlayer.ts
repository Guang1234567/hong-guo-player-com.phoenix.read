// Client-side direct CDN CENC-AES-CTR player engine.
// Strategy 1 (Desktop, Android, iOS 17.1+): Range fetch + local AES-128-CTR + MSE / ManagedMediaSource.
// Strategy 2 (All iOS versions / Safari / WeChat / MSE-less WebViews): Full CDN fetch (~3-10MB) +
// local in-place AES-128-CTR decryption + clean native MP4 Blob URL.
// Zero server video bandwidth, zero server ffmpeg load, instant native seeking.

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import { createCencDecryptor, type CencDecryptor } from './aesCtr'
import {
  buildInitSegment,
  buildMediaSegment,
  locateMoovBox,
  parseMoov,
  stripCencFromMp4,
  type ParsedMp4,
} from './cencMp4'

const MAX_FULL_BLOB_BYTES = 96 * 1024 * 1024 // 96 MiB safety cap for full-download Blob fallback
const MAX_SEGMENT_RETRIES = 4 // 连续段拉取/解密/追加失败的最大次数，超过则触发上层降级
const RETRY_BACKOFF_MS = 600 // 段失败退避基数（线性递增）
const SB_UPDATE_TIMEOUT_MS = 6000 // SourceBuffer updateend 等待超时，错过事件也不永久挂起

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

interface MediaSourceCtorLike {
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

function getStandardMediaSource(): MediaSourceCtorLike | null {
  if (typeof window === 'undefined') return null
  if (isIosWebKit()) return null
  if (typeof MediaSource !== 'undefined') return MediaSource
  return null
}

export class DirectPlaybackUnsupportedError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'DirectPlaybackUnsupportedError'
  }
}

export class DirectCencSession {
  private video: HTMLVideoElement
  private stream: StreamOption
  private mediaSource: MediaSource | null = null
  private objectUrl = ''
  private usingSrcObject = false
  private parsed: ParsedMp4 | null = null
  private decryptor: CencDecryptor | null = null
  private activeUrl = ''

  private videoSb: SourceBuffer | null = null
  private audioSb: SourceBuffer | null = null
  private abortCtrl = new AbortController()
  private destroyed = false

  private loadedSegments = new Set<number>()
  private nextSegIndex = 0
  private seqNum = 1
  private pumping = false
  private pumpQueued = false
  private seekToken = 0
  private failCount = 0

  /** Fatal, unrecoverable playback error in MSE direct mode; wired to Vue layer to degrade gracefully. */
  onFatalError: ((err: Error) => void) | null = null

  private onTimeUpdateBound: () => void
  private onSeekingBound: () => void

  constructor(video: HTMLVideoElement, stream: StreamOption) {
    this.video = video
    this.stream = stream
    this.onTimeUpdateBound = () => this.schedulePump()
    this.onSeekingBound = () => this.handleSeeking()
  }

  static canAttempt(stream: StreamOption): boolean {
    if (!stream.direct_url) return false
    // Private App codec (bytevc2) has no decoder in the browser MSE either
    if (isUnsupportedCodec(stream.codec)) return false
    // Separate-audio DASH titles cannot be remuxed from a single MP4 URL
    if (stream.has_separate_audio) return false
    return true
  }

  private getCandidateUrls(): string[] {
    const candidates = [this.stream.direct_url!]
    if (this.stream.backup_url && this.stream.backup_url !== this.stream.direct_url) {
      candidates.push(this.stream.backup_url)
    }
    return candidates
  }

  private usingBlobMode = false

  get isBlobMode(): boolean {
    return this.usingBlobMode
  }

  async start(startSeconds = 0): Promise<void> {
    if (!DirectCencSession.canAttempt(this.stream)) {
      throw new DirectPlaybackUnsupportedError('Stream ineligible for direct playback')
    }

    const msCtor = getStandardMediaSource()
    if (msCtor) {
      try {
        await this.startMseMode({ ctor: msCtor, isManaged: false }, startSeconds)
        return
      } catch (err) {
        if (this.destroyed) return
        // Clean up any partial MSE attachment before falling back to native decrypted Blob MP4
        this.cleanupMseAttachment()
        // If we already failed on missing key, no point retrying via Blob
        if (err instanceof DirectPlaybackUnsupportedError && err.message.includes('Missing CENC key')) {
          throw err
        }
      }
    }

    if (this.destroyed) return
    await this.startFullBlobMode(startSeconds)
  }

  /** Switch an active MSE session to full client-side Blob MP4 playback on runtime decode error. */
  async fallbackToBlob(startSeconds = 0): Promise<void> {
    if (this.destroyed || this.usingBlobMode) {
      throw new DirectPlaybackUnsupportedError('Already in Blob mode or destroyed')
    }
    this.abortCtrl.abort()
    this.abortCtrl = new AbortController()
    this.cleanupMseAttachment()
    await this.startFullBlobMode(startSeconds)
  }

  private async startMseMode(
    msInfo: { ctor: MediaSourceCtorLike; isManaged: boolean },
    startSeconds: number,
  ): Promise<void> {
    const candidates = this.getCandidateUrls()

    // 1. Fetch leading bytes and parse complete moov atom directly from CDN
    let moovBytes: Uint8Array | null = null
    let moovOffsetInBuf = 0
    let moovSize = 0
    let lastErr: unknown = null

    for (const url of candidates) {
      try {
        const prefixRes = await this.fetchRange(url, 0, 524287)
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
          const restRes = await this.fetchRange(url, prefix.byteLength, loc.start + loc.size - 1)
          const rest = restRes.data
          const combined = new Uint8Array(prefix.byteLength + rest.byteLength)
          combined.set(prefix, 0)
          combined.set(rest, prefix.byteLength)
          moovBytes = combined
          moovOffsetInBuf = loc.start
          moovSize = loc.size
        }
        this.activeUrl = url
        break
      } catch (e) {
        if (this.destroyed) return
        lastErr = e
      }
    }

    if (this.destroyed) return
    if (!moovBytes || !this.activeUrl) {
      throw lastErr instanceof Error ? lastErr : new DirectPlaybackUnsupportedError('Failed to fetch moov from CDN')
    }

    const parsed = parseMoov(moovBytes, moovOffsetInBuf, moovSize)
    if (!parsed.videoTrack || parsed.segments.length === 0) {
      throw new DirectPlaybackUnsupportedError('No playable video track parsed')
    }

    // Verify browser MSE / ManagedMediaSource support for the exact video & audio codecs
    const videoMime = this.pickSupportedVideoMime(msInfo.ctor, parsed.videoTrack.mimeCodec)
    if (!videoMime) {
      throw new DirectPlaybackUnsupportedError(`MSE does not support video codec: ${parsed.videoTrack.mimeCodec}`)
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

    if ((parsed.videoTrack.encrypted || parsed.audioTrack?.encrypted) && !this.stream.key_hex) {
      throw new DirectPlaybackUnsupportedError('Missing CENC key for encrypted stream')
    }
    if (this.stream.key_hex && !this.decryptor) {
      this.decryptor = await createCencDecryptor(this.stream.key_hex)
    }
    if (this.destroyed) return

    this.parsed = parsed

    // 2. Attach MediaSource / ManagedMediaSource to <video> and append clean Init Segments
    const ms = new msInfo.ctor()
    this.mediaSource = ms

    const sourceOpened = new Promise<void>((resolve, reject) => {
      const timer = setTimeout(() => {
        ms.removeEventListener('sourceopen', onOpen)
        reject(new Error('MediaSource open timeout'))
      }, 4500)
      const onOpen = () => {
        clearTimeout(timer)
        ms.removeEventListener('sourceopen', onOpen)
        resolve()
      }
      ms.addEventListener('sourceopen', onOpen)
    })

    if (msInfo.isManaged) {
      // iOS 17.1+ ManagedMediaSource requires disableRemotePlayback = true and srcObject binding
      try {
        ;(this.video as HTMLVideoElement & { disableRemotePlayback?: boolean }).disableRemotePlayback = true
      } catch {
        // ignore
      }
      this.video.removeAttribute('src')
      ;(this.video as HTMLVideoElement & { srcObject: unknown }).srcObject = ms
      this.usingSrcObject = true
    } else {
      this.objectUrl = URL.createObjectURL(ms)
      this.video.src = this.objectUrl
      this.usingSrcObject = false
    }
    this.video.load()
    await sourceOpened
    if (this.destroyed || ms.readyState !== 'open') return

    if (parsed.durationSec > 0) {
      try {
        ms.duration = parsed.durationSec
      } catch {
        // ignore if browser defers duration
      }
    }

    this.videoSb = ms.addSourceBuffer(videoMime)
    if (audioMime && parsed.audioTrack) {
      this.audioSb = ms.addSourceBuffer(audioMime)
    }

    await this.appendToBuffer(this.videoSb, buildInitSegment(parsed.videoTrack))
    if (this.audioSb && parsed.audioTrack) {
      await this.appendToBuffer(this.audioSb, buildInitSegment(parsed.audioTrack))
    }
    if (this.destroyed) return

    // Position at initial resume point if requested
    const startAt = startSeconds > 1 && startSeconds < parsed.durationSec - 2 ? startSeconds : 0
    this.nextSegIndex = this.findSegmentForTime(startAt)
    if (startAt > 0) {
      this.video.currentTime = startAt
    }

    this.video.addEventListener('timeupdate', this.onTimeUpdateBound)
    this.video.addEventListener('seeking', this.onSeekingBound)

    // Kick off first GOP immediately
    this.schedulePump()
  }

  /**
   * Universal client-side fallback for iOS Safari (<17.1 or ManagedMediaSource rejection),
   * WeChat/WebView, or browsers without MSE HEVC: downloads the complete short-drama MP4 (~3-10MB)
   * directly from upstream CDN, decrypts CENC samples in-place, strips encryption boxes,
   * and feeds a standard clear MP4 Blob URL to native <video>. Zero server traffic.
   */
  private async startFullBlobMode(startSeconds: number): Promise<void> {
    if (this.stream.size && this.stream.size > MAX_FULL_BLOB_BYTES) {
      throw new DirectPlaybackUnsupportedError('Episode file too large for full Blob decryption')
    }

    const candidates = this.getCandidateUrls()
    let rawMp4: Uint8Array | null = null
    let lastErr: unknown = null

    for (const url of candidates) {
      try {
        const resp = await fetch(url, { signal: this.abortCtrl.signal })
        if (!resp.ok) {
          throw new Error(`CDN HTTP ${resp.status}`)
        }
        const cl = Number(resp.headers.get('content-length') || 0)
        if (cl > MAX_FULL_BLOB_BYTES) {
          throw new DirectPlaybackUnsupportedError('Episode file exceeds Blob size limit')
        }
        rawMp4 = new Uint8Array(await resp.arrayBuffer())
        this.activeUrl = url
        break
      } catch (e) {
        if (this.destroyed) return
        lastErr = e
      }
    }

    if (this.destroyed) return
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
      if (!this.stream.key_hex) {
        throw new DirectPlaybackUnsupportedError('Missing CENC key for encrypted stream')
      }
      if (!this.decryptor) {
        this.decryptor = await createCencDecryptor(this.stream.key_hex)
      }
      if (this.destroyed) return

      for (const track of [parsed.videoTrack, parsed.audioTrack]) {
        if (!track || !track.encrypted) continue
        for (let i = 0; i < track.samples.length; i++) {
          if (this.destroyed) return
          const s = track.samples[i]
          if (!s.iv || s.size <= 0 || s.offset + s.size > rawMp4.byteLength) continue
          const slice = rawMp4.subarray(s.offset, s.offset + s.size)
          const plain = await this.decryptor.decrypt(slice, s.iv, s.subsamples)
          rawMp4.set(plain, s.offset)
        }
      }
    }
    if (this.destroyed) return

    const clearMp4 = stripCencFromMp4(rawMp4, loc.start, loc.size)
    const blobBytes = new Uint8Array(new ArrayBuffer(clearMp4.byteLength))
    blobBytes.set(clearMp4)
    const blob = new Blob([blobBytes], { type: 'video/mp4' })
    this.objectUrl = URL.createObjectURL(blob)

    this.video.srcObject = null
    this.usingSrcObject = false
    this.usingBlobMode = true
    this.video.preload = 'auto'
    this.video.src = this.objectUrl
    this.video.load()

    const startAt = startSeconds > 1 && startSeconds < parsed.durationSec - 2 ? startSeconds : 0
    if (startAt > 0) {
      const seekOnReady = () => {
        this.video.removeEventListener('loadedmetadata', seekOnReady)
        if (!this.destroyed) {
          try {
            this.video.currentTime = startAt
          } catch {
            // ignore
          }
        }
      }
      this.video.addEventListener('loadedmetadata', seekOnReady)
    }
  }

  private cleanupMseAttachment() {
    this.video.removeEventListener('timeupdate', this.onTimeUpdateBound)
    this.video.removeEventListener('seeking', this.onSeekingBound)
    if (this.mediaSource && this.mediaSource.readyState === 'open') {
      try {
        this.mediaSource.endOfStream()
      } catch {
        // ignore
      }
    }
    if (this.usingSrcObject) {
      try {
        this.video.srcObject = null
      } catch {
        // ignore
      }
      this.usingSrcObject = false
    }
    if (this.objectUrl) {
      URL.revokeObjectURL(this.objectUrl)
      this.objectUrl = ''
    }
    this.mediaSource = null
    this.videoSb = null
    this.audioSb = null
    this.parsed = null
    this.loadedSegments.clear()
    this.nextSegIndex = 0
    this.failCount = 0
  }

  destroy() {
    if (this.destroyed) return
    this.destroyed = true
    this.seekToken++
    this.abortCtrl.abort()
    this.cleanupMseAttachment()
  }

  private pickSupportedVideoMime(msCtor: MediaSourceCtorLike, codec: string): string {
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

  private findSegmentForTime(sec: number): number {
    if (!this.parsed || this.parsed.segments.length === 0) return 0
    const segs = this.parsed.segments
    for (let i = 0; i < segs.length; i++) {
      if (sec < segs[i].endSec) return i
    }
    return segs.length - 1
  }

  private isTimeBuffered(sec: number): boolean {
    const b = this.video.buffered
    for (let i = 0; i < b.length; i++) {
      if (sec >= b.start(i) - 0.25 && sec <= b.end(i) - 0.1) return true
    }
    return false
  }

  private handleSeeking() {
    if (this.destroyed || !this.parsed) return
    const target = this.video.currentTime
    const targetSeg = this.findSegmentForTime(target)
    if (this.isTimeBuffered(target) && this.loadedSegments.has(targetSeg)) {
      this.schedulePump()
      return
    }
    // Cancel in-flight segment fetch and jump immediately to target GOP!
    this.seekToken++
    this.abortCtrl.abort()
    this.abortCtrl = new AbortController()
    this.failCount = 0
    this.nextSegIndex = targetSeg
    this.schedulePump()
  }

  private schedulePump() {
    if (this.destroyed) return
    if (this.pumping) {
      this.pumpQueued = true
      return
    }
    void this.pumpLoop()
  }

  private async pumpLoop() {
    if (this.pumping || this.destroyed || !this.parsed) return
    this.pumping = true
    try {
      while (!this.destroyed) {
        this.pumpQueued = false
        const token = this.seekToken
        const segs = this.parsed.segments
        const curTime = this.video.currentTime

        // Find next unloaded segment within 22s lookahead window
        let segIdx = this.nextSegIndex
        while (segIdx < segs.length && this.loadedSegments.has(segIdx)) {
          segIdx++
        }
        this.nextSegIndex = segIdx

        if (segIdx >= segs.length) {
          // If the final segment is loaded and no gaps remain ahead, signal endOfStream
          if (this.mediaSource && this.mediaSource.readyState === 'open' && !this.videoSb?.updating && !this.audioSb?.updating) {
            try {
              this.mediaSource.endOfStream()
            } catch {
              // ignore
            }
          }
          break
        }

        const seg = segs[segIdx]
        // Stop prefetching if we already have >= 22s buffered ahead of playhead
        if (seg.startSec > curTime + 22 && this.isTimeBuffered(curTime)) {
          break
        }

        await this.evictOldBuffers(curTime)
        if (this.destroyed || token !== this.seekToken) continue

        try {
          await this.fetchDecryptAndAppend(segIdx, token)
          this.failCount = 0
        } catch (e: any) {
          if (this.destroyed || token !== this.seekToken || e?.name === 'AbortError') {
            continue
          }
          this.failCount++
          // 主备 CDN 交替，缓解单节点限速 / 瞬断
          const backup = this.stream.backup_url
          if (backup && backup !== this.activeUrl) {
            this.activeUrl = backup
          } else if (backup) {
            this.activeUrl = this.stream.direct_url || backup
          }
          if (this.failCount < MAX_SEGMENT_RETRIES) {
            await sleep(RETRY_BACKOFF_MS * this.failCount)
            if (this.destroyed || token !== this.seekToken) continue
            continue
          }
          // 连续失败：通知上层降级（本地全量 Blob 解密 → 服务端代理流），避免永久缓冲转圈
          const fatal = e instanceof Error ? e : new Error(String(e))
          this.onFatalError?.(fatal)
          break
        }

        if (!this.pumpQueued && seg.endSec > this.video.currentTime + 22) {
          break
        }
      }
    } finally {
      this.pumping = false
      if (this.pumpQueued && !this.destroyed) {
        this.schedulePump()
      }
    }
  }

  private async fetchDecryptAndAppend(segIdx: number, token: number) {
    if (!this.parsed || !this.videoSb) return
    const seg = this.parsed.segments[segIdx]
    if (seg.maxByte < seg.minByte) {
      this.loadedSegments.add(segIdx)
      return
    }

    const range = await this.fetchRange(this.activeUrl, seg.minByte, seg.maxByte)
    const rawRange = range.data
    const baseStart = range.start
    if (this.destroyed || token !== this.seekToken) return

    const vTrack = this.parsed.videoTrack!
    const vSamples = vTrack.samples.slice(seg.videoStart, seg.videoEnd)
    const vPayloads: Uint8Array[] = new Array(vSamples.length)
    for (let i = 0; i < vSamples.length; i++) {
      const s = vSamples[i]
      const slice = this.sliceSample(rawRange, baseStart, s.offset, s.size)
      vPayloads[i] =
        vTrack.encrypted && this.decryptor && s.iv
          ? await this.decryptor.decrypt(slice, s.iv, s.subsamples)
          : slice
    }
    if (this.destroyed || token !== this.seekToken) return

    const vSegBytes = buildMediaSegment(vTrack.id, this.seqNum++, vSamples, vPayloads)
    await this.appendToBuffer(this.videoSb, vSegBytes)

    if (this.audioSb && this.parsed.audioTrack && seg.audioEnd > seg.audioStart) {
      const aTrack = this.parsed.audioTrack
      const aSamples = aTrack.samples.slice(seg.audioStart, seg.audioEnd)
      const aPayloads: Uint8Array[] = new Array(aSamples.length)
      for (let i = 0; i < aSamples.length; i++) {
        const s = aSamples[i]
        const slice = this.sliceSample(rawRange, baseStart, s.offset, s.size)
        aPayloads[i] =
          aTrack.encrypted && this.decryptor && s.iv
            ? await this.decryptor.decrypt(slice, s.iv, s.subsamples)
            : slice
      }
      if (this.destroyed || token !== this.seekToken) return
      const aSegBytes = buildMediaSegment(aTrack.id, this.seqNum++, aSamples, aPayloads)
      await this.appendToBuffer(this.audioSb, aSegBytes)
    }

    this.loadedSegments.add(segIdx)
    this.nextSegIndex = segIdx + 1
  }

  /** 按实际 Range 起始偏移截取样本；越界直接抛错，避免静默截断出垃圾数据。 */
  private sliceSample(raw: Uint8Array, baseStart: number, offset: number, size: number): Uint8Array {
    const rel = offset - baseStart
    if (rel < 0 || size <= 0 || rel + size > raw.byteLength) {
      throw new Error(`sample out of range: rel=${rel} size=${size} buf=${raw.byteLength}`)
    }
    return raw.subarray(rel, rel + size)
  }

  private async fetchRange(
    url: string,
    start: number,
    end: number,
  ): Promise<{ data: Uint8Array; start: number }> {
    const resp = await fetch(url, {
      headers: { Range: `bytes=${start}-${end}` },
      signal: this.abortCtrl.signal,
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
    return { data, start: actualStart }
  }

  private async appendToBuffer(sb: SourceBuffer, data: Uint8Array): Promise<void> {
    if (this.destroyed || !this.mediaSource || this.mediaSource.readyState !== 'open') return
    if (sb.updating) {
      await waitUpdateEnd(sb)
    }
    if (this.destroyed || !this.mediaSource || this.mediaSource.readyState !== 'open') return
    const copy = new Uint8Array(new ArrayBuffer(data.byteLength))
    copy.set(data)
    sb.appendBuffer(copy)
    await waitUpdateEnd(sb)
  }

  private async evictOldBuffers(curTime: number) {
    const cutoff = curTime - 35
    if (cutoff <= 2) return
    for (const sb of [this.videoSb, this.audioSb]) {
      if (!sb || this.destroyed || !this.mediaSource || this.mediaSource.readyState !== 'open') continue
      if (sb.buffered.length > 0 && sb.buffered.start(0) < cutoff - 5) {
        if (sb.updating) await waitUpdateEnd(sb)
        if (this.destroyed) return
        try {
          sb.remove(0, cutoff)
          await waitUpdateEnd(sb)
        } catch {
          // ignore
        }
      }
    }
    if (this.parsed) {
      for (const idx of this.loadedSegments) {
        if (this.parsed.segments[idx].endSec < cutoff) {
          this.loadedSegments.delete(idx)
        }
      }
    }
  }
}

function waitUpdateEnd(sb: SourceBuffer): Promise<void> {
  return new Promise((resolve) => {
    let settled = false
    const finish = () => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      sb.removeEventListener('updateend', done)
      sb.removeEventListener('error', done)
      resolve()
    }
    const done = finish
    // 错过 updateend / error 事件时，超时兜底释放，避免 pump 永久挂起
    const timer = setTimeout(finish, SB_UPDATE_TIMEOUT_MS)
    sb.addEventListener('updateend', done)
    sb.addEventListener('error', done)
  })
}
