// 单 SB offset（旧通路）Transport 层：只负责按 URL 取字节，不含选片 / 淘汰 / 重试等决策。
//
// 对齐后端 single_buf_offset 出口（按需 seek，不预切段）：
//   {base}/init                           fMP4 初始化段（ftyp+moov）
//   {base}/play?seek_tick=<刻度>           续片锚点：上一片边界关键帧 PTS 原始刻度，无损喂库
//   {base}/play?seek_pts=<秒>              起播/拖拽：呈现轴 PTS 目标秒，后端换算刻度
//
// 本通路分片片内归零，需解析回传的起点 DTS 解码轴秒交 Engine 设 timestampOffset 拼轴。
// 裸 TCP 基址拼址复用 client.toMediaUrl；外部 AbortSignal（seek / 销毁）透传，本地超时抛带
// 名字的错误，交给 Policy / Engine 的重试链区分对待。

import { toMediaUrl } from '@/api/client'
import type { VffMseOffsetInitResult, VffMseOffsetPlayResult } from './types'

const INIT_TIMEOUT_MS = 8000
const PLAY_TIMEOUT_MS = 12000

async function fetchWithTimeout(
  url: string,
  external: AbortSignal,
  ms: number,
): Promise<Response> {
  const ctrl = new AbortController()
  const timer = setTimeout(() => ctrl.abort(), ms)
  const onExternalAbort = () => ctrl.abort()
  if (external.aborted) {
    ctrl.abort()
  } else {
    external.addEventListener('abort', onExternalAbort, { once: true })
  }
  try {
    const resp = await fetch(url, { signal: ctrl.signal })
    clearTimeout(timer)
    external.removeEventListener('abort', onExternalAbort)
    return resp
  } catch (e) {
    clearTimeout(timer)
    external.removeEventListener('abort', onExternalAbort)
    if (external.aborted) throw e
    if (ctrl.signal.aborted) {
      const err = new Error(`vffmse-so request timeout after ${ms}ms: ${url}`)
      err.name = 'VffMseTimeoutError'
      throw err
    }
    throw e
  }
}

/** 读秒头；缺失/非法返回 -1。 */
function readSecHeader(resp: Response, name: string): number {
  const raw = resp.headers.get(name)
  if (raw === null) return -1
  const v = Number.parseFloat(raw)
  return Number.isFinite(v) && v >= 0 ? v : -1
}

/** 传输层实例：绑定一条流的 base URL 与中止信号。 */
export class VffMseOffsetTransport {
  private readonly base: string

  constructor(
    baseURL: string,
    private readonly signal: AbortSignal,
  ) {
    this.base = toMediaUrl(baseURL)
  }

  /** 取 fMP4 初始化段（ftyp+moov），附带整集标称时长秒（X-Duration-Sec）。 */
  async fetchInit(): Promise<VffMseOffsetInitResult> {
    const resp = await fetchWithTimeout(`${this.base}/init`, this.signal, INIT_TIMEOUT_MS)
    if (!resp.ok) throw new Error(`vffmse-so init HTTP ${resp.status}`)
    const bytes = new Uint8Array(await resp.arrayBuffer())
    return { bytes, durationSec: readSecHeader(resp, 'X-Duration-Sec') }
  }

  /**
   * 取一片 moof+mdat。target.tick 为上一片 boundary 关键帧 PTS 原始刻度（≥0 时无损回传
   * seek_tick 喂库）；否则用 target.ptsSec 呈现秒（起播/拖拽），后端换算刻度。
   */
  async fetchPlay(target: { ptsSec: number; tick: number }): Promise<VffMseOffsetPlayResult> {
    const tick = Number.isFinite(target.tick) && target.tick >= 0 ? Math.floor(target.tick) : -1
    const sec = Number.isFinite(target.ptsSec) && target.ptsSec > 0 ? target.ptsSec : 0
    const query = tick >= 0 ? `seek_tick=${tick}` : `seek_pts=${encodeURIComponent(sec)}`
    const resp = await fetchWithTimeout(
      `${this.base}/play?${query}`,
      this.signal,
      PLAY_TIMEOUT_MS,
    )
    if (!resp.ok) throw new Error(`vffmse-so play @${sec.toFixed(2)}s HTTP ${resp.status}`)
    const bytes = new Uint8Array(await resp.arrayBuffer())
    // 本片起点 DTS 解码轴秒（后端 X-Seg-Start-Dts-Sec）：喂 timestampOffset 对齐 tfdt 基准；
    // 缺失/非法记 -1。
    let segStartDtsSec = -1
    const rawStart = resp.headers.get('X-Seg-Start-Dts-Sec')
    if (rawStart !== null) {
      const v = Number.parseFloat(rawStart)
      if (Number.isFinite(v) && v >= 0) segStartDtsSec = v
    }
    // 下一关键帧 PTS 呈现轴秒（后端 X-Next-Key-Pts-Sec）：仅水位/currentTime 同轴比较；
    // 缺失记 -1。
    let nextKeyPtsSec = -1
    const raw = resp.headers.get('X-Next-Key-Pts-Sec')
    if (raw !== null) {
      const v = Number.parseFloat(raw)
      if (Number.isFinite(v) && v >= 0) nextKeyPtsSec = v
    }
    // 同一关键帧 PTS 原始刻度（后端 X-Next-Key-Pts-Tick）：下一片无损 seek_tick 喂库；
    // 缺失/非法记 -1。
    let nextKeyPtsTick = -1
    const rawTick = resp.headers.get('X-Next-Key-Pts-Tick')
    if (rawTick !== null) {
      const v = Number.parseInt(rawTick, 10)
      if (Number.isFinite(v) && v >= 0) nextKeyPtsTick = v
    }
    return { bytes, segStartDtsSec, nextKeyPtsSec, nextKeyPtsTick }
  }
}
