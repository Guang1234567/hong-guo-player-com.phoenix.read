// 播放器统一抽象层（函数式）。
//
// 各 vffmse MSE 引擎都返回同一个 BasePlayerSession 接口对象；SeamlessPlayer 只依赖这个接口，
// 不直接引用具体引擎。
//
// 分层：
//  - createBaseContext / createMseContext：闭包工厂产出上下文；底座装元素 / 流 / 发射器 /
//    事件桥 / 播放控制 / 销毁标记，MSE 上下文在其上组合叠加 SB、分片泵、回源中止与致命错误通道。
//  - EngineAdapter：引擎适配器接口，由各 source 工厂实现，接管 SB、分片泵、seek、回收等私有编排。
//  - createPlayerSession：统一薄外壳工厂，把 BasePlayerSession 调用委托给上下文与适配器。

import type { StreamOption } from '@/api/client'
import { EngineAdapter, PlayerMode } from './playerSource'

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
  /** 是否处于全量 Blob 原生播放模式。 */
  readonly isBlobMode: boolean

  // --- 生命周期与控制 ------------------------------------------------------

  /** 开始播放，可选从 startSec 起播。 */
  start(startSec?: number): Promise<void>
  /** 拖动进度条 / 快捷键seek 到指定秒。 */
  seekTo(sec: number): void
  /** 当前全局播放位置（秒）。 */
  getPosition(): number
  play(): void
  pause(): void
  setRate(rate: number): void
  applyVolume(volume: number, muted: boolean): void
  /** 释放全部资源（abort 请求、revokeObjectURL、解绑事件、关闭 MSE）。 */
  dispose(): void

  /** 订阅事件，返回取消订阅函数。 */
  on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void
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
 * 公共底座上下文：两类引擎共用的元素 / 流 / 发射器 / 事件桥 / 播放控制 / 销毁标记。
 * 适配器工厂只依赖这组底座成员；MSE 专属能力由 MseContext 在其上组合叠加。
 */
export interface BaseContext {
  readonly video: HTMLVideoElement
  readonly stream: StreamOption
  readonly emitter: Emitter
  destroyed: boolean
  statusBound: Record<string, () => void>
  /** 片内归零路线的全局起点补偿秒（vff offset 口径）；全局轴路线恒 0。 */
  offsetSec: number

  on<K extends keyof PlayerEvents>(event: K, cb: PlayerEvents[K]): () => void
  emitStatus(status: PlayerStatus, err?: Error): void
  bridgeVideoEvents(): void
  unbridgeVideoEvents(): void
  seekTo(sec: number): void
  /** 当前全局播放位置（秒）；片内归零路线已叠加 offsetSec。 */
  getPosition(): number
  play(): void
  pause(): void
  setRate(rate: number): void
  applyVolume(volume: number, muted: boolean): void
  /** 中止在途请求；底座直喂无回源请求，默认空操作，MSE 上下文覆写。 */
  abort(): void
}

/**
 * MSE 扩展上下文：公共底座与 MSE 专属能力的交叉组合（类型组合，非继承层级）。
 * 仅 vffmse 系引擎持有；直喂引擎只依赖 BaseContext。
 */
export type MseContext = BaseContext & {
  abortCtrl: AbortController
  readonly signal: AbortSignal
  pumping: boolean
  /** MSE 会话内不可恢复的致命错误；交回 Vue 层降级到原生标签直喂。 */
  onFatalError: ((err: Error) => void) | null
  appendBytes(sb: SourceBuffer, data: Uint8Array): Promise<void>
  waitForSourceOpen(ms: MediaSource): Promise<void>
  fatal(err: Error): void
}

/** 创建公共底座上下文：元素 / 流 / 发射器 / 事件桥 / 播放控制 / 销毁标记。 */
export function createBaseContext(video: HTMLVideoElement, stream: StreamOption): BaseContext {
  const emitter = createEmitter()
  const statusBound: Record<string, () => void> = {}

  const base: BaseContext = {
    video,
    stream,
    emitter,
    destroyed: false,
    statusBound,
    offsetSec: 0,

    on(event, cb) {
      return emitter.on(event, cb)
    },

    emitStatus(status, err) {
      emitter.emit('status', status, err)
    },

    /** 把 <video> 原生事件映射成引擎状态事件，并转发 duration / timeupdate。 */
    bridgeVideoEvents() {
      const map: Record<string, PlayerStatus> = {
        waiting: 'buffering',
        canplay: 'ready',
        playing: 'playing',
        pause: 'paused',
        ended: 'ended',
      }
      for (const [ev, status] of Object.entries(map)) {
        const bound = () => base.emitStatus(status)
        statusBound[ev] = bound
        video.addEventListener(ev, bound)
      }
      const onErr = () => {
        const e = video.error ? new Error(`video error code ${video.error.code}`) : new Error('video error')
        base.emitStatus('error', e)
        emitter.emit('fatal', e)
      }
      statusBound.error = onErr
      video.addEventListener('error', onErr)
      const onMeta = () => {
        if (Number.isFinite(video.duration) && video.duration > 0) {
          emitter.emit('duration', base.offsetSec + video.duration)
        }
      }
      statusBound.loadedmetadata = onMeta
      video.addEventListener('loadedmetadata', onMeta)
      const onTime = () => {
        const off = base.offsetSec
        const bufferedEnd = video.buffered.length > 0 ? video.buffered.end(video.buffered.length - 1) : video.currentTime
        const dur = Number.isFinite(video.duration) ? video.duration : 0
        emitter.emit('timeupdate', off + video.currentTime, off + bufferedEnd, off + dur)
      }
      statusBound.timeupdate = onTime
      video.addEventListener('timeupdate', onTime)
    },

    unbridgeVideoEvents() {
      for (const [ev, bound] of Object.entries(statusBound)) {
        video.removeEventListener(ev, bound)
      }
      for (const ev of Object.keys(statusBound)) delete statusBound[ev]
    },

    seekTo(sec: number) {
      if (base.destroyed) return
      try {
        video.currentTime = Math.max(0, sec)
      } catch {
        // ignore
      }
    },

    getPosition() {
      return base.offsetSec + video.currentTime
    },

    play() {
      video.play().catch(() => { })
    },

    pause() {
      video.pause()
    },

    setRate(rate: number) {
      video.playbackRate = rate
    },

    applyVolume(volume: number, muted: boolean) {
      video.volume = volume
      video.muted = muted
    },

    abort() {
      // 直喂无在途回源请求，无需中止；MSE 上下文覆写为中止 AbortController。
    },
  }

  return base
}

/** 创建 MSE 上下文：展开公共底座后叠加 SB / 泵 / 回源中止 / 致命错误（组合，非继承）。 */
export function createMseContext(video: HTMLVideoElement, stream: StreamOption): MseContext {
  const base = createBaseContext(video, stream)
  const abortCtrl = new AbortController()

  const ctx: MseContext = {
    ...base,
    abortCtrl,
    get signal(): AbortSignal {
      return abortCtrl.signal
    },
    pumping: false,
    onFatalError: null,

    /** 不可恢复错误：同步给旧回调通道并走发射器，供上层降级。 */
    fatal(err: Error) {
      ctx.onFatalError?.(err)
      base.emitter.emit('fatal', err)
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

    abort() {
      abortCtrl.abort()
    },
  }

  return ctx
}

/**
 * 统一会话薄外壳工厂：持有共享上下文与引擎适配器，返回 BasePlayerSession 对象，方法逐条委托。
 * 上下文由 contextFactory 闭包在装配现场捕获 video/stream 后产出；外壳不再中转这两个值。
 * 具体引擎只补判定谓词与适配器工厂，不再各自复制控制与事件桥代码。
 */
export function createPlayerSession<C extends BaseContext>(
  contextFactory: () => C,
  adapterFactory: (ctx: C) => EngineAdapter,
): BasePlayerSession {
  const ctx = contextFactory()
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
      adapter.seekTo(sec)
    },

    getPosition() {
      return ctx.getPosition()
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
      ctx.abort()
      adapter.cleanup()
      ctx.unbridgeVideoEvents()
    },
  }
}

