// Engine 层：双 SB 全局连续轴通路的 MSE 编排（双 SourceBuffer：videoSb / audioSb）。
//
// 编排与旧双 sb 引擎一致：视频、音频分轨双块，各建一条 SourceBuffer 分别追加；音视频按
// 各自完整 PTS 喂入，A/V 对齐交还浏览器解码器时钟（mpv 式同步），不在泵侧按视频水位裁音频。
// 唯一差异是时间轴口径：两轨分片 tfdt 都已由后端回写成整集绝对位置，SourceBuffer.timestampOffset
// 均恒置 0，不再按回传各轨起点 DTS 秒拼轴。
//
// 预取、淘汰窗口、重试退避、EoS 判定委托 Policy（可插拔），取字节委托 Transport。
// 共享上下文（事件桥 / 音量 / 倍速 / 快照续播 / appendBytes 等待 updateend）复用
// playerSession 的 createMseContext，Engine 只补私有编排。

import type { MseContext, PlayerMode } from '../../playerSession'
import { waitUpdateEnd } from '../../playerSession'
import { EngineAdapter, MseSessionUnsupportedError } from '../../playerSource'
import { VffMseDualGlobalTransport, type VffMseDualGlobalPaths } from './transport'
import type {
  VffMseDualGlobalInitResult,
  VffMseDualGlobalPlayResult,
} from './types'
import { MpvDemuxPolicy } from '../mpvPolicy'
import type { DemuxPolicy } from '../policy'

/**
 * 取件源端口：双 SB 全局轴编排只依赖本接口，不关心片是后端 HTTP 出口还是浏览器本地
 * TS 组片。两条实现同构返回双轨 init / 双轨 fMP4 + 下一关键帧锚点。
 */
export interface DualGlobalSource {
  fetchInit(): Promise<VffMseDualGlobalInitResult>
  fetchPlay(target: { ptsSec: number; tick: number }): Promise<VffMseDualGlobalPlayResult>
  /** seek / 交接后标记源失效（可选）；本地源据此复位在途状态。 */
  markDirty?(): void
  /** seek / 交接重建后刷新中止信号（可选）；注入式单例源持构造期旧 signal，需随当期 controller 更新。 */
  setSignal?(signal: AbortSignal): void
}

/** HTTP 后端出口适配器：把 VffMseDualGlobalTransport 包成 DualGlobalSource 端口。 */
class HttpDualGlobalSource implements DualGlobalSource {
  private readonly inner: VffMseDualGlobalTransport

  constructor(baseURL: string, signal: AbortSignal, paths?: VffMseDualGlobalPaths) {
    this.inner = new VffMseDualGlobalTransport(baseURL, signal, paths)
  }

  fetchInit(): Promise<VffMseDualGlobalInitResult> {
    return this.inner.fetchDualInit()
  }

  fetchPlay(target: { ptsSec: number; tick: number }): Promise<VffMseDualGlobalPlayResult> {
    return this.inner.fetchDualPlay(target)
  }
}

/** 视频轨 mime：HEVC / H.264 兜底。 */
function pickVideoMime(msCtor: typeof MediaSource, codec: string): string {
  const c = (codec || '').toLowerCase()
  const parts: string[] = []
  if (c.includes('hevc') || c.includes('h265') || c.includes('hvc') || c.includes('bytevc1')) {
    parts.push('hvc1.1.6.L120.90', 'hev1.1.6.L120.90')
  } else if (c.includes('h264') || c.includes('avc')) {
    parts.push('avc1.640028')
  } else {
    parts.push('hvc1.1.6.L120.90', 'avc1.640028')
  }
  for (const v of parts) {
    try {
      if (msCtor.isTypeSupported(`video/mp4; codecs="${v}"`)) return `video/mp4; codecs="${v}"`
    } catch {
      /* ignore */
    }
  }
  return ''
}

/** 音频轨 mime：AAC 40.2；不支持返回空串。 */
function pickAudioMime(msCtor: typeof MediaSource): string {
  const cand = 'audio/mp4; codecs="mp4a.40.2"'
  try {
    if (msCtor.isTypeSupported(cand)) return cand
  } catch {
    /* ignore */
  }
  return ''
}

export interface VffMseDualGlobalEngineDeps {
  policy?: DemuxPolicy
  /** 后端出口路由段覆盖；缺省走 ffmpeg 双 SB 全局轴路径，纯 Go 通路传自身路径。 */
  transportPaths?: VffMseDualGlobalPaths
  /** 会话模式标识覆盖；缺省为 vffmse-dual-global，纯 Go / 纯 TS 通路传自身模式以参与热切换去重。 */
  mode?: PlayerMode
  /** 注入现成取件源（纯 TS 本地组片通路）；缺省按 transportPaths 构造 HTTP 后端出口适配器。 */
  source?: DualGlobalSource
}

/** 创建双 SB 全局轴引擎适配器；policy 缺省用 MpvDemuxPolicy。 */
export function createVffMseDualGlobalEngine(ctx: MseContext, deps: VffMseDualGlobalEngineDeps = {}): EngineAdapter {
  const policy = deps.policy ?? new MpvDemuxPolicy()
  const transportPaths = deps.transportPaths
  const injectedSource = deps.source
  const engineMode: PlayerMode = deps.mode ?? 'vffmse-dual-global'

  const state = {
    mediaSource: null as MediaSource | null,
    objectUrl: '',
    videoSb: null as SourceBuffer | null,
    audioSb: null as SourceBuffer | null,
    transport: null as DualGlobalSource | null,
    transportDirty: false,
    inFlight: false,
    pendingSeekSec: 0,
    seekToken: 0,
    pumpQueued: false,
    ended: false,
    needDropBuffers: false,
    failCount: 0,
    /** 上一片回传的下一视频关键帧 PTS 呈现轴秒；<0 表示无锚点（到结尾或空档 seek 后失效）。 */
    nextKeyPts: -1,
    /** 同一关键帧 PTS 原始流刻度整数；下一片无损 seek_tick 喂库，不经秒浮点往返。<0 无锚点。 */
    nextKeyPtsTick: -1,
    /** 后端已读到 EOF（回传 nextKeyPts<0）：无下一片，播到缓冲尾即结束，不再回源。 */
    atEnd: false,
    /** 首片媒体帧是否已追加成功；此前浏览器复位 currentTime 派发的 seeking 属起播抖动，不参与 seek 判定。 */
    firstMediaAppended: false,
    /** 后端静态表回传的整集标称时长秒；<=0 表示未知，currentDuration 回退 video.duration。 */
    durationSec: 0,
  }

  // --- 缓冲 / 定位工具 -----------------------------------------------------

  function bufferedEnd(): number {
    const b = ctx.video.buffered
    return b.length ? b.end(b.length - 1) : ctx.video.currentTime
  }

  function isTimeBuffered(sec: number): boolean {
    const b = ctx.video.buffered
    for (let i = 0; i < b.length; i++) {
      if (sec >= b.start(i) - 0.05 && sec <= b.end(i) - 0.1) return true
    }
    return false
  }

  /** 贴边容差：播放头落在缓冲尾部这一小段内视为「即将续上」，不触发重建式 seek。 */
  const EDGE_TOLERANCE = 0.3

  /** 目标是否已被缓冲覆盖（含贴边余量），供 seeking 去抖判断：刚探出缓冲尾一小段也算贴边。 */
  function nearBuffered(sec: number): boolean {
    const b = ctx.video.buffered
    for (let i = 0; i < b.length; i++) {
      if (sec >= b.start(i) - 0.05 && sec <= b.end(i) + 0.15) return true
    }
    return false
  }

  /** 播放头所在缓冲段；返回段起点与段尾。不在任何段返回 null。 */
  function segmentAt(sec: number): { start: number; end: number } | null {
    const b = ctx.video.buffered
    for (let i = 0; i < b.length; i++) {
      if (sec >= b.start(i) - 0.05 && sec <= b.end(i) + 0.15) {
        return { start: b.start(i), end: b.end(i) }
      }
    }
    return null
  }

  /**
   * 续片锚点：优先用后端回传的下一关键帧 PTS 秒（与 currentTime/buffered 同轴）；锚点
   * 缺失或已落在缓冲尾之后过远时，回退到缓冲尾。不回退到上一已缓冲 GOP。
   */
  function anchorNextKey(buffered: number): number {
    if (state.nextKeyPts >= 0 && state.nextKeyPts > buffered - EDGE_TOLERANCE) {
      return state.nextKeyPts
    }
    return buffered
  }

  /** 整集时长：优先后端静态表回传的标称秒；其次 MSE 从 moov 派生的 video.duration；未知返回 0。 */
  function currentDuration(): number {
    if (state.durationSec > 0) return state.durationSec
    const d = ctx.video.duration
    return Number.isFinite(d) && d > 0 ? d : 0
  }

  /** 续播分片入缓冲后再定位；未覆盖前保持等待，避免缓冲为空时过早 seek 被重置。 */
  function maybeApplyPendingSeek(): void {
    if (ctx.destroyed || state.pendingSeekSec <= 0) return
    if (isTimeBuffered(state.pendingSeekSec)) {
      try {
        ctx.video.currentTime = state.pendingSeekSec
      } catch {
        /* ignore */
      }
      state.pendingSeekSec = 0
      return
    }
    const b = ctx.video.buffered
    for (let i = 0; i < b.length; i++) {
      const start = b.start(i)
      if (start >= state.pendingSeekSec - 0.5 && start <= state.pendingSeekSec + 2) {
        try {
          ctx.video.currentTime = start
        } catch {
          /* ignore */
        }
        state.pendingSeekSec = 0
        return
      }
    }
    let bestIdx = -1
    let bestDist = Infinity
    for (let i = 0; i < b.length; i++) {
      const start = b.start(i)
      if (start < state.pendingSeekSec - 0.05) continue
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
        /* ignore */
      }
      state.pendingSeekSec = 0
    }
  }

  /** 双轨 SB 清单；音频 sb 未建时仅视频。 */
  function allBuffers(): SourceBuffer[] {
    return [state.videoSb, state.audioSb].filter(
      (sb): sb is SourceBuffer => sb !== null,
    )
  }

  async function dropBuffers(): Promise<void> {
    for (const sb of allBuffers()) {
      if (sb.buffered.length > 0) {
        if (sb.updating) await waitUpdateEnd(sb)
        if (ctx.destroyed) return
        try {
          const end = sb.buffered.end(sb.buffered.length - 1)
          sb.remove(0, end)
          await waitUpdateEnd(sb)
        } catch {
          /* ignore */
        }
      }
      // timestampOffset 是 SB 持久属性，remove 只清区间、不清偏移：重建 seek / 交接续播清
      // 缓冲时上一轮末片残留的 offset 会被新片继承。全局轴通路 offset 本就恒 0，这里再
      // 显式归零，避免旧会话残留非 0 偏移污染新片。
      try {
        if (!sb.updating) sb.timestampOffset = 0
      } catch {
        /* ignore */
      }
    }
  }

  async function evictOldBuffers(now: number): Promise<void> {
    const cutoff = policy.evictCutoff(now)
    if (cutoff <= 2) return
    if (ctx.destroyed || !state.mediaSource || state.mediaSource.readyState !== 'open') return
    for (const sb of allBuffers()) {
      if (sb.buffered.length > 0 && sb.buffered.start(0) < cutoff - 5) {
        if (sb.updating) await waitUpdateEnd(sb)
        if (ctx.destroyed) return
        try {
          sb.remove(0, cutoff)
          await waitUpdateEnd(sb)
        } catch {
          /* ignore */
        }
      }
    }
  }

  /** 双轨是否都不在追加中；任一 updating 则本轮不 EoS、不重建追加。 */
  function anyUpdating(): boolean {
    return allBuffers().some((sb) => sb.updating)
  }

  // --- 取片 / 追加 ----------------------------------------------------------

  function ensureTransport(): DualGlobalSource {
    if (!state.transport || state.transportDirty) {
      if (injectedSource) {
        injectedSource.markDirty?.()
        injectedSource.setSignal?.(ctx.signal)
        state.transport = injectedSource
      } else {
        state.transport = new HttpDualGlobalSource(ctx.stream.vffmse_url ?? '', ctx.signal, transportPaths)
      }
      state.transportDirty = false
    }
    return state.transport
  }

  async function appendPlay(targetSec: number, tick: number, token: number): Promise<void> {
    if (state.inFlight || !state.videoSb) return
    state.inFlight = true
    try {
      const result = await ensureTransport().fetchPlay({ ptsSec: targetSec, tick })
      if (ctx.destroyed || token !== state.seekToken) return
      // 不做前置 GOP 去重：相邻分片的边界关键帧按后端 cut-here 归属下一片，贴边帧交给
      // MSE / 解码器自然对齐；Engine 只追加，不按时间轴判重、不跨缺口修补（对齐 mpv
      // demux 连续队列语义）。锚点与 atEnd 只采纳后端回传的 nextKey（PTS）。
      // 全局轴口径：两轨分片 tfdt 已带绝对位置，offset 恒 0；残留非 0 offset 复位 0，
      // 避免在绝对基准上再叠一次旧 offset 双摆错位。
      if (state.videoSb.timestampOffset !== 0) {
        if (state.videoSb.updating) await waitUpdateEnd(state.videoSb)
        if (ctx.destroyed || token !== state.seekToken) return
        state.videoSb.timestampOffset = 0
      }
      await ctx.appendBytes(state.videoSb, result.video)
      if (ctx.destroyed || token !== state.seekToken) return

      if (state.audioSb && result.audio && result.audio.byteLength > 0) {
        if (state.audioSb.timestampOffset !== 0) {
          if (state.audioSb.updating) await waitUpdateEnd(state.audioSb)
          if (ctx.destroyed || token !== state.seekToken) return
          state.audioSb.timestampOffset = 0
        }
        await ctx.appendBytes(state.audioSb, result.audio)
        if (ctx.destroyed || token !== state.seekToken) return
      }

      // 锚点只在本片成功追加后更新；失配/销毁的旧片不影响新会话锚点。
      state.firstMediaAppended = true
      state.nextKeyPts = result.nextKeyPtsSec
      state.nextKeyPtsTick = result.nextKeyPtsTick
      state.atEnd = result.nextKeyPtsSec < 0
      console.log(
        `[vffmse-dg-append] pts=${targetSec.toFixed(2)} tick=${tick} vBytes=${result.video.byteLength} aBytes=${result.audio?.byteLength ?? 0} nextKeyPts=${result.nextKeyPtsSec.toFixed(2)} nextTick=${result.nextKeyPtsTick}`,
      )
      maybeApplyPendingSeek()
    } finally {
      state.inFlight = false
    }
  }

  // --- 取片泵 ----------------------------------------------------------------

  function schedulePump(): void {
    if (ctx.destroyed) return
    if (ctx.pumping) {
      state.pumpQueued = true
      return
    }
    void playPump()
  }

  async function playPump(): Promise<void> {
    if (ctx.pumping || ctx.destroyed) return
    ctx.pumping = true
    try {
      if (state.ended && state.mediaSource) {
        try {
          ;(state.mediaSource as unknown as { removeEndOfStream(): void }).removeEndOfStream()
        } catch {
          /* ignore */
        }
        state.ended = false
      }
      while (!ctx.destroyed) {
        state.pumpQueued = false
        const token = state.seekToken
        const now = ctx.video.currentTime
        const buffered = bufferedEnd()

        if (state.needDropBuffers) {
          state.needDropBuffers = false
          await dropBuffers()
          if (ctx.destroyed || token !== state.seekToken) break
        }

        let target = -1
        let targetTick = -1
        const seg = segmentAt(now)
        const covered = seg !== null

        // 后端已读到 EOF（nextKeyPts<0）：后续无数据，不再回源。EOS 是「无更多数据」的
        // 声明，不要求播放头贴近缓冲尾——末段音视频末帧对齐缺口可能让播放头停在距尾
        // 一小段，贴边条件会卡住永不 EOS、永不触发 ended（片尾死锁）。只要双 SB 都不在
        // 更新中就结束流，浏览器播完已缓冲帧后自然出 ended；updating 中则本轮跳过，
        // 等下一次 timeupdate / waiting 进泵重试。
        if (state.atEnd) {
          if (
            state.mediaSource &&
            state.mediaSource.readyState === 'open' &&
            !anyUpdating()
          ) {
            try {
              state.mediaSource.endOfStream()
            } catch {
              /* ignore */
            }
            state.ended = true
          }
          break
        }

        // 续播 / 重建定位：目标秒尚未被缓冲时，直接按它 seek 取片，不从 0 顺序慢拉；
        // 片追加覆盖目标后由 maybeApplyPendingSeek 定位播放头，并清零 pendingSeekSec。
        const seekTarget =
          state.pendingSeekSec > 0 && !isTimeBuffered(state.pendingSeekSec)
            ? state.pendingSeekSec
            : -1

        if (seekTarget >= 0) {
          // 目标落在两片 GOP 间隙时（本片末帧 < 目标 < 下一首帧），按秒 BACKWARD 会重复
          // 回退到前一关键帧、永远跨不过去。本片已回传前方边界关键帧锚点时，优先无损
          // 带 tick 直接取下一 GOP；锚点缺失（重建首片，锚点已清）才按目标秒回源。
          if (
            state.nextKeyPtsTick >= 0 &&
            state.nextKeyPts > state.pendingSeekSec - EDGE_TOLERANCE
          ) {
            target = state.nextKeyPts
            targetTick = state.nextKeyPtsTick
          } else {
            target = seekTarget
          }
        } else if (!covered) {
          // 播放头脱离所有缓冲段（真空档 / GOP 边界缺口）：优先锚定前方下一关键帧 PTS，
          // 向前补片；无前方锚点才按当前秒 seek，避免回头落进旧已缓冲 GOP 原地打转。
          if (state.nextKeyPts >= 0 && state.nextKeyPts > now + EDGE_TOLERANCE) {
            target = state.nextKeyPts
            targetTick = state.nextKeyPtsTick
          } else {
            target = now
            state.nextKeyPts = -1
            state.nextKeyPtsTick = -1
          }
        } else if (policy.shouldPrefetchAhead(now, seg.end)) {
          // 预取按「播放头所在段的尾部」判，不能用最远一段的尾部。前端只负责追加，
          // 不做跨缺口前跳修补（mpv 连续队列无此步）；续片锚定后端回传的下一关键帧。
          target = anchorNextKey(buffered)
          targetTick = state.nextKeyPtsTick
        } else {
          // 当前段余量够：若补到整集结尾则 EoS，否则停泵等 timeupdate / waiting。
          if (policy.shouldEnded(now, buffered, currentDuration())) {
            if (
              state.mediaSource &&
              state.mediaSource.readyState === 'open' &&
              !anyUpdating()
            ) {
              try {
                state.mediaSource.endOfStream()
              } catch {
                /* ignore */
              }
            }
            state.ended = true
          }
          break
        }

        await evictOldBuffers(now)
        if (ctx.destroyed || token !== state.seekToken) break

        try {
          await appendPlay(target, targetTick, token)
          state.failCount = 0
        } catch (e) {
          if (ctx.destroyed || token !== state.seekToken || (e as Error)?.name === 'AbortError') break
          state.failCount++
          if (state.failCount <= policy.maxRetries()) {
            await sleep(policy.backoffMs(state.failCount))
            if (ctx.destroyed || token !== state.seekToken) break
            continue
          }
          ctx.fatal(e instanceof Error ? e : new Error(String(e)))
          break
        }

        if (!state.pumpQueued && seg && !policy.shouldPrefetchAhead(now, seg.end)) {
          break
        }
      }
    } finally {
      ctx.pumping = false
      if (state.pumpQueued && !ctx.destroyed) schedulePump()
    }
  }

  // --- seek ----------------------------------------------------------------

  /**
   * 显式 seek：目标不在缓冲段内时，MSE 会把 currentTime 当场钳回最近可播点，所以不能先
   * 赋值 currentTime 再从 seeking 事件读目标。这里直接记住目标秒、清缓冲按秒重建回源，
   * 待目标被新片覆盖后由 maybeApplyPendingSeek 再拨播放头。目标已缓冲时走原生微调。
   */
  function requestSeek(sec: number): void {
    if (ctx.destroyed) return
    const target = Math.max(0, sec)
    if (isTimeBuffered(target)) {
      state.pendingSeekSec = 0
      try {
        ctx.video.currentTime = target
      } catch {
        /* ignore */
      }
      schedulePump()
      return
    }
    state.seekToken++
    ctx.abortCtrl.abort()
    ctx.abortCtrl = new AbortController()
    state.transportDirty = true
    state.failCount = 0
    state.ended = false
    state.inFlight = false
    state.needDropBuffers = true
    state.nextKeyPts = -1
    state.nextKeyPtsTick = -1
    state.atEnd = false
    state.pendingSeekSec = target
    schedulePump()
  }

  function handleSeeking(): void {
    if (ctx.destroyed) return
    // 首片媒体帧尚未追加：新 MediaSource 打开 / init 段阶段浏览器把 currentTime 复位到 0 派发的
    // seeking 属起播抖动，不能据此覆盖 start 锚定的 pendingSeekSec，否则续播位置被冲回 0。
    if (!state.firstMediaAppended) return
    // 显式重建 seek 进行中：清缓冲 / 空窗期浏览器触发的 seeking 钳回抖动，不覆盖 pendingSeek。
    if (state.pendingSeekSec > 0 && state.needDropBuffers) return
    const target = ctx.video.currentTime
    // 贴边已被缓冲覆盖：原地等泵续片，不 abort、不重建，避免播放头贴边界抖动反复打断在飞请求。
    if (nearBuffered(target)) {
      state.pendingSeekSec = 0
      schedulePump()
      return
    }
    // 同一 seek 窗口已在重建：不重复 abort / 自增 token，等当前重建落地，抑制 abort 风暴。
    if (state.needDropBuffers && Math.abs(target - state.pendingSeekSec) < EDGE_TOLERANCE) {
      return
    }
    requestSeek(target)
  }

  // --- 生命周期 ------------------------------------------------------------

  async function start(startSeconds = 0): Promise<void> {
    const transport = ensureTransport()
    state.transport = transport

    const ms = new MediaSource()
    state.mediaSource = ms
    state.objectUrl = URL.createObjectURL(ms)
    ctx.video.src = state.objectUrl
    ctx.video.load()
    await ctx.waitForSourceOpen(ms)
    if (ctx.destroyed || ms.readyState !== 'open') return

    const videoMime = pickVideoMime(MediaSource, ctx.stream.codec ?? '')
    if (!videoMime) throw new MseSessionUnsupportedError('MSE does not support vffmse-dual-global codecs', 'vffmse-dual-global')
    state.videoSb = ms.addSourceBuffer(videoMime)
    state.videoSb.addEventListener('error', () => {
      const e = ctx.video.error
      console.log(`[vffmse-dg-sb-error] video SourceBuffer error; videoError=${e ? `${e.code}:${e.message}` : 'null'}`)
    })

    // 双轨 init：先拉双块。
    const init = await transport.fetchInit()
    if (ctx.destroyed) return

    // 先把两条 SB 都建齐，再统一追加 init。WebView2 的 MSE 实现里，任意一条 SB 一旦
    // appendBuffer 定型后，同一 MediaSource 不允许再 addSourceBuffer（QuotaExceeded）；
    // 若像原先那样先追加视频 init 再建 audioSb，第二条会直接被拒、引擎中断、不出片。
    const audioMime = pickAudioMime(MediaSource)
    if (init.audio && init.audio.byteLength > 0 && audioMime) {
      state.audioSb = ms.addSourceBuffer(audioMime)
      state.audioSb.addEventListener('error', () => {
        const e = ctx.video.error
        console.log(`[vffmse-dg-sb-error] audio SourceBuffer error; videoError=${e ? `${e.code}:${e.message}` : 'null'}`)
      })
    }

    await ctx.appendBytes(state.videoSb, init.video)
    if (ctx.destroyed) return
    if (state.audioSb && init.audio && init.audio.byteLength > 0) {
      await ctx.appendBytes(state.audioSb, init.audio)
      if (ctx.destroyed) return
    }

    // empty_moov 的 init 段不带标称时长，浏览器派生不出 video.duration；用后端静态表
    // 回传的整集秒赋值 MediaSource.duration，供进度/续播钳制与 shouldEnded 判定。
    if (init.durationSec > 0) {
      state.durationSec = init.durationSec
      try {
        ms.duration = init.durationSec
      } catch {
        /* ignore */
      }
    }

    const dur = currentDuration()
    const startAt = startSeconds > 1 && (dur <= 0 || startSeconds < dur - 2) ? startSeconds : 0
    state.pendingSeekSec = startAt

    ctx.video.addEventListener('timeupdate', onTimeUpdateBound)
    ctx.video.addEventListener('seeking', onSeekingBound)
    ctx.video.addEventListener('waiting', onWaitBound)
    ctx.video.addEventListener('stalled', onWaitBound)
    ctx.bridgeVideoEvents()
    schedulePump()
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
        /* ignore */
      }
    }
    if (state.objectUrl) {
      URL.revokeObjectURL(state.objectUrl)
      state.objectUrl = ''
    }
    try {
      ctx.video.removeAttribute('src')
    } catch {
      /* ignore */
    }
    state.mediaSource = null
    state.videoSb = null
    state.audioSb = null
    state.transport = null
    state.inFlight = false
    state.pendingSeekSec = 0
    state.failCount = 0
    state.nextKeyPts = -1
    state.nextKeyPtsTick = -1
    state.atEnd = false
    state.durationSec = 0
  }

  const onTimeUpdateBound = () => schedulePump()
  const onSeekingBound = () => handleSeeking()
  const onWaitBound = () => schedulePump()

  return {
    mode: engineMode,
    isBlobMode: false,
    start,
    seekTo: requestSeek,
    cleanup,
  }
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}
