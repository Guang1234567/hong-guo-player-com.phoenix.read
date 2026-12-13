// 播放器统一抽象层（函数式）。
//
// directPlayer（浏览器本地 CENC 解密 + MSE）与 proxyMsePlayer（后端 ffmpeg 解密转封装 + MSE）
// 都返回同一个 BasePlayerSession 接口对象；SeamlessPlayer 只依赖这个接口，不直接引用具体引擎。
//
// 分层：
//  - createSessionContext：闭包工厂产出共享上下文（元素 / 流 / 发射器 / 中止控制器 / 事件桥 /
//    播放控制 / MSE 工具）；引擎私有编排留在各自适配器。
//  - EngineAdapter：引擎适配器接口，由各 source 工厂实现，接管 SB、分片泵、seek、回收等私有编排。
//  - createPlayerSession：统一薄外壳工厂，把 BasePlayerSession 调用委托给上下文与适配器。
//
// 接口把一次播放拆成三个可区分的阶段方法：
//  - loadManifest()：只读一次的元数据（moov 解析结果 / 服务端分片清单）；
//  - appendInit()：SourceBuffer 初始化时只追加一次的初始化段（ftyp+moov / track init）；
//  - fetchFragment(index)：可独立失败、独立重试、反复取的媒体分片。

import type { StreamOption } from '@/api/client'
import { EngineAdapter, PlayerFragment, PlayerManifest, PlayerMode } from './playerSource'

export type { PlayerMode } from './playerSource'

/**
 * 引擎切换 / 重载前采集的播放感知快照。编排层在销毁旧实例前从 <video> 读取，
 * 新会话据此恢复到用户上一次看到的状态；倍速、音量/静音由偏好层另行恢复，不在此快照内。
 */
export interface PlaybackSnapshot {
  /** 旧会话是否处于暂停（false = 期望新会话自动起播）。 */
  paused: boolean
  /** 续播位置（秒）。 */
  position: number
  /** 整集重载（切路线/清晰度/模式）场景：暂停意图以父组件最新 prop 为准，规避时序错位。 */
  fromReload?: boolean
}

/** 播放器对外暴露的粗粒度状态，供 UI 直接映射控件。 */
export type PlayerStatus =
  | 'idle'
  | 'buffering'
  | 'ready'
  | 'playing'
  | 'paused'
  | 'ended'
  | 'error'

export interface PlayerEvents {
  /** 状态变化：UI 据此显示缓冲圈 / 播放键 / 错误条。 */
  status: (status: PlayerStatus, err?: Error) => void
  /** 播放进度、已缓冲到的位置、总时长。 */
  timeupdate: (currentSec: number, bufferedEnd: number, duration: number) => void
  /** 总时长已知 / 变化。 */
  duration: (durationSec: number) => void
  /** 不可恢复的致命错误，交回上层降级。 */
  fatal: (err: Error) => void
  /** 引擎类型切换通知。 */
  modeChange: (mode: PlayerMode) => void
}

export interface BasePlayerSession {
  readonly mode: PlayerMode
  /** 是否处于全量 Blob 原生播放模式（仅 direct 引擎可能为 true）。 */
  readonly isBlobMode: boolean

  // --- 三阶段流水线 -------------------------------------------------------

  /** 阶段一：只读一次，拉取 / 解析分片元数据。 */
  //loadManifest(): Promise<PlayerManifest>
  /** 阶段二：SB 初始化时追加一次初始化段。 */
  //appendInit(): Promise<void>
  /** 阶段三：取第 index 个分片；可独立失败、重试、反复取。 */
 //fetchFragment(index: number): Promise<PlayerFragment>

  // --- 生命周期与控制 ------------------------------------------------------

  /** 开始播放，可选从 startSec 起播。 */
  start(startSec?: number): Promise<void>
  /** 拖动进度条 / 快捷键seek 到指定秒。 */
  seekTo(sec: number): void
  play(): void
  pause(): void
  setRate(rate: number): void
  applyVolume(volume: number, muted: boolean): void
  /** 释放全部资源（abort 请求、revokeObjectURL、解绑事件、关闭 MSE）。 */
  dispose(): void

  /** 订阅事件，返回取消订阅函数。 */
  on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void

  /** 可选：MSE → 本地全量 Blob 解密降级（仅 direct 引擎实现）。 */
  fallbackToBlob?(startSec?: number): Promise<void>
}

/** 工厂 hints：把组件侧的偏好 / 环境能力传给引擎选择逻辑。 */
export interface PlayerHints {
  preferProxy: boolean
  ffmpegAvailable: boolean
}

/** 类型安全的事件发射器接口（闭包工厂产出）。 */
export interface Emitter {
  on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void
  off<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): void
  emit<K extends keyof PlayerEvents>(event: K, ...args: Parameters<PlayerEvents[K]>): void
}

/** 简易类型安全的事件发射器，供各引擎复用。 */
export function createEmitter(): Emitter {
  const handlers = new Map<keyof PlayerEvents, Set<unknown>>()

  function off<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): void {
    ; (handlers.get(event) as Set<PlayerEvents[K]> | undefined)?.delete(cb)
  }

  function on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void {
    const set = (handlers.get(event) as Set<PlayerEvents[K]> | undefined) ?? new Set<PlayerEvents[K]>()
    set.add(cb)
    handlers.set(event, set)
    return () => off(event, cb)
  }

  function emit<K extends keyof PlayerEvents>(event: K, ...args: Parameters<PlayerEvents[K]>): void {
    const set = handlers.get(event) as Set<PlayerEvents[K]> | undefined
    if (!set) return
    set.forEach((cb) => {
      try {
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        ; (cb as (...a: any[]) => void)(...args)
      } catch {
        // 单个订阅者抛错不影响其他订阅者
      }
    })
  }

  return { on, off, emit }
}

/** 引擎能否尝试该流的静态判定，由工厂统一调用。 */
export type PlayerFactoryCheck = (stream: StreamOption) => boolean

/** SourceBuffer updateend 等待超时（毫秒）：错过事件也不永久挂起泵循环。 */
export const SB_UPDATE_TIMEOUT_MS = 6000

/**
 * 等待 SourceBuffer 结束当前追加；updateend / error / 超时三者其一即返回。
 * 返回 true = 收到 updateend / error 正常结束；false = 超时兜底返回（SB 可能仍在 updating），
 * 调用方据此决定是否把本次追加判为失败重试，而不是带着 updating 状态继续投下一片。
 */
export function waitUpdateEnd(sb: SourceBuffer): Promise<boolean> {
  return new Promise((resolve) => {
    let settled = false
    let timedOut = false
    const finish = () => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      sb.removeEventListener('updateend', done)
      sb.removeEventListener('error', done)
      resolve(!timedOut)
    }
    const done = finish
    const timer = setTimeout(() => {
      timedOut = true
      console.warn(`[sb-update-timeout] SourceBuffer still updating after ${SB_UPDATE_TIMEOUT_MS}ms`)
      finish()
    }, SB_UPDATE_TIMEOUT_MS)
    sb.addEventListener('updateend', done)
    sb.addEventListener('error', done)
  })
}

// --- 组合式共享上下文 -------------------------------------------------------

/**
 * 两类引擎逐字重复的会话状态与能力（组合式共享上下文）：
 * 元素 / 流 / 发射器 / 中止控制器 / 销毁标记 / 泵标记 / 事件桥 / 播放控制 / MSE 工具。
 * 适配器通过 `ctx` 访问这些共享部分；引擎私有编排留在各自适配器内。
 */
export interface SessionContext {
  readonly video: HTMLVideoElement
  readonly stream: StreamOption
  readonly emitter: Emitter
  abortCtrl: AbortController
  destroyed: boolean
  pumping: boolean
  statusBound: Record<string, () => void>
  /** MSE 会话内不可恢复的致命错误；交回 Vue 层降级到原生标签直喂。 */
  onFatalError: ((err: Error) => void) | null
  readonly signal: AbortSignal

  on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void
  emitStatus(status: PlayerStatus, err?: Error): void
  bridgeVideoEvents(): void
  unbridgeVideoEvents(): void
  seekTo(sec: number): void
  play(): void
  pause(): void
  setRate(rate: number): void
  applyVolume(volume: number, muted: boolean): void
  fatal(err: Error): void
  waitForSourceOpen(ms: MediaSource): Promise<void>
  appendBytes(sb: SourceBuffer, data: Uint8Array): Promise<void>
}

/** 创建共享上下文；可变生命周期状态挂在返回对象上，供适配器与外壳共享读写。 */
export function createSessionContext(video: HTMLVideoElement, stream: StreamOption): SessionContext {
  const emitter = createEmitter()

  const ctx: SessionContext = {
    video,
    stream,
    emitter,
    abortCtrl: new AbortController(),
    destroyed: false,
    pumping: false,
    statusBound: {},
    onFatalError: null,

    get signal(): AbortSignal {
      return ctx.abortCtrl.signal
    },

    on(event, cb) {
      return emitter.on(event, cb)
    },

    emitStatus(status, err) {
      emitter.emit('status', status, err)
    },

    /** 把 <video> 原生事件映射成引擎状态事件，并转发 duration / timeupdate。 */
    bridgeVideoEvents() {
      const v = ctx.video
      const map: Record<string, PlayerStatus> = {
        waiting: 'buffering',
        canplay: 'ready',
        playing: 'playing',
        pause: 'paused',
        ended: 'ended',
      }
      for (const [ev, status] of Object.entries(map)) {
        const bound = () => ctx.emitStatus(status)
        ctx.statusBound[ev] = bound
        v.addEventListener(ev, bound)
      }
      const onErr = () => {
        const e = v.error ? new Error(`video error code ${v.error.code}`) : new Error('video error')
        ctx.emitStatus('error', e)
        emitter.emit('fatal', e)
      }
      ctx.statusBound.error = onErr
      v.addEventListener('error', onErr)
      const onMeta = () => {
        if (Number.isFinite(v.duration) && v.duration > 0) {
          emitter.emit('duration', v.duration)
        }
      }
      ctx.statusBound.loadedmetadata = onMeta
      v.addEventListener('loadedmetadata', onMeta)
      const onTime = () => {
        const bufferedEnd = v.buffered.length > 0 ? v.buffered.end(v.buffered.length - 1) : v.currentTime
        const dur = Number.isFinite(v.duration) ? v.duration : 0
        emitter.emit('timeupdate', v.currentTime, bufferedEnd, dur)
      }
      ctx.statusBound.timeupdate = onTime
      v.addEventListener('timeupdate', onTime)
    },

    unbridgeVideoEvents() {
      const v = ctx.video
      for (const [ev, bound] of Object.entries(ctx.statusBound)) {
        v.removeEventListener(ev, bound)
      }
      ctx.statusBound = {}
    },

    seekTo(sec: number) {
      if (ctx.destroyed) return
      try {
        ctx.video.currentTime = Math.max(0, sec)
      } catch {
        // ignore
      }
    },

    play() {
      ctx.video.play().catch(() => { })
    },

    pause() {
      ctx.video.pause()
    },

    setRate(rate: number) {
      ctx.video.playbackRate = rate
    },

    applyVolume(volume: number, muted: boolean) {
      ctx.video.volume = volume
      ctx.video.muted = muted
    },

    /** 不可恢复错误：同步给旧回调通道并走发射器，供上层降级。 */
    fatal(err: Error) {
      ctx.onFatalError?.(err)
      emitter.emit('fatal', err)
    },

    /** 等待 MediaSource 进入 sourceopen；4.5s 未打开则拒绝。 */
    waitForSourceOpen(ms: MediaSource): Promise<void> {
      return new Promise((resolve, reject) => {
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
    },

    /** 追加一段拷贝到指定 SB；调用方需先确认 destroyed / MS readyState。 */
    async appendBytes(sb: SourceBuffer, data: Uint8Array): Promise<void> {
      if (sb.updating) {
        const ready = await waitUpdateEnd(sb)
        if (!ready) throw new Error('SourceBuffer timed out waiting for prior updateend')
      }
      if (ctx.destroyed) return
      const copy = new Uint8Array(new ArrayBuffer(data.byteLength))
      copy.set(data)
      // 投料不等于贴尾：帧落在哪一段由段内 DTS/PTS 决定，与追加顺序无关；
      // 例如 [70~92] 拼到旧的 [90~112] 前面，重叠处旧帧被新帧替换。
      // segments 模式下顺序由时间戳而非追加顺序决定：
      // https://developer.mozilla.org/en-US/docs/Web/API/SourceBuffer/mode
      sb.appendBuffer(copy)
      const done = await waitUpdateEnd(sb)
      if (!done) throw new Error('SourceBuffer timed out finishing appendBuffer')
    },
  }

  return ctx
}

/**
 * 统一会话薄外壳工厂：持有共享上下文与引擎适配器，返回 BasePlayerSession 对象，方法逐条委托。
 * 具体引擎只补判定谓词与适配器工厂，不再各自复制控制与事件桥代码。
 */
export function createPlayerSession(
  video: HTMLVideoElement,
  stream: StreamOption,
  adapterFactory: (ctx: SessionContext) => EngineAdapter,
): BasePlayerSession {
  const ctx = createSessionContext(video, stream)
  const adapter = adapterFactory(ctx)

  return {
    get mode(): PlayerMode {
      return adapter.mode
    },
    get isBlobMode(): boolean {
      return adapter.isBlobMode
    },

    on(event, cb) {
      return ctx.on(event, cb)
    },

    start(startSec?: number) {
      return adapter.start(startSec)
    },

    seekTo(sec: number) {
      // MSE 分片流引擎走显式重建 seek（不被浏览器钳回）；未实现再回退原生 currentTime。
      if (adapter.seekTo) {
        adapter.seekTo(sec)
      } else {
        ctx.seekTo(sec)
      }
    },

    play() {
      ctx.play()
    },

    pause() {
      ctx.pause()
    },

    setRate(rate: number) {
      ctx.setRate(rate)
    },

    applyVolume(volume: number, muted: boolean) {
      ctx.applyVolume(volume, muted)
    },

    dispose() {
      if (ctx.destroyed) return
      ctx.destroyed = true
      ctx.abortCtrl.abort()
      adapter.cleanup()
      ctx.unbridgeVideoEvents()
    },

    fallbackToBlob(startSec?: number) {
      return adapter.fallbackToBlob?.(startSec) ?? Promise.resolve()
    },
  }
}

