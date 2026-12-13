// Transport 层：只负责按 URL 取字节，不含选片 / 淘汰 / 重试等决策。
//
// 两通路对齐后端 vffmse（形态乙，按需按秒 seek，不预切段）：
//   {base}/init              fMP4 初始化段（ftyp+moov）
//   {base}/play?seek_dts=s  从解码轴目标秒起读出的一片 moof+mdat
//
// 裸 TCP 基址拼址复用 client.toMediaUrl；外部 AbortSignal（seek / 销毁）透传，
// 本地超时抛带名字的错误，交给 Policy / Engine 的重试链区分对待。

import { toMediaUrl } from '@/api/client'
import type { VffMsePlayResult } from './types'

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
      const err = new Error(`vffmse request timeout after ${ms}ms: ${url}`)
      err.name = 'VffMseTimeoutError'
      throw err
    }
    throw e
  }
}

/** 传输层实例：绑定一条流的 base URL 与中止信号。 */
export class VffMseTransport {
  private readonly base: string

  constructor(
    baseURL: string,
    private readonly signal: AbortSignal,
  ) {
    this.base = toMediaUrl(baseURL)
  }

  /** 取 fMP4 初始化段（ftyp+moov）。 */
  async fetchInit(): Promise<Uint8Array> {
    const resp = await fetchWithTimeout(`${this.base}/init`, this.signal, INIT_TIMEOUT_MS)
    if (!resp.ok) throw new Error(`vffmse init HTTP ${resp.status}`)
    return new Uint8Array(await resp.arrayBuffer())
  }

  /** 从解码轴目标秒起取一片 moof+mdat；seekDts 为目标关键帧 DTS 秒（全链路 DTS）。 */
  async fetchPlay(seekDts: number): Promise<VffMsePlayResult> {
    const sec = Number.isFinite(seekDts) && seekDts > 0 ? seekDts : 0
    const resp = await fetchWithTimeout(
      `${this.base}/play?seek_dts=${encodeURIComponent(sec)}`,
      this.signal,
      PLAY_TIMEOUT_MS,
    )
    if (!resp.ok) throw new Error(`vffmse play @${sec.toFixed(2)}s HTTP ${resp.status}`)
    const bytes = new Uint8Array(await resp.arrayBuffer())
    // 本片起点 DTS 解码轴秒（后端 X-Seg-Start-Dts-Sec）：喂 timestampOffset 对齐；
    // 缺失/非法记 -1。
    let segStartSec = -1
    const rawStart = resp.headers.get('X-Seg-Start-Dts-Sec')
    if (rawStart !== null) {
      const v = Number.parseFloat(rawStart)
      if (Number.isFinite(v) && v >= 0) segStartSec = v
    }
    // 下一关键帧 DTS 解码轴秒（后端 X-Next-Key-Sec）；下一片 seek_dts 锚点；缺失记 -1。
    let nextKeySec = -1
    const raw = resp.headers.get('X-Next-Key-Sec')
    if (raw !== null) {
      const v = Number.parseFloat(raw)
      if (Number.isFinite(v) && v >= 0) nextKeySec = v
    }
    return { bytes, segStartSec, nextKeySec }
  }
}
