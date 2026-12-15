// 双 SB offset（旧通路）传输层：只负责按 URL 取双块字节，不含选片 / 淘汰 / 重试等决策。
//
// 对齐后端 dual_buf_offset 出口（按需 seek，不预切段）：
//   {base}/dual_init                          双轨 init（[videoInit][audioInit]）
//   {base}/dual_play?seek_tick=<刻度>           续片锚点：上一片边界关键帧 PTS 原始刻度，无损喂库
//   {base}/dual_play?seek_pts=<秒>              起播/拖拽：呈现轴 PTS 目标秒，后端换算刻度
//
// body 布局 [视频块][音频块]；各轨字节长度走 X-Video-Bytes / X-Audio-Bytes，前端按长度
// 切分。本通路分片片内归零，需解析各轨起点 DTS 解码轴秒交 Engine 设对应 sb offset 拼轴。
// 裸 TCP 基址拼址复用 client.toMediaUrl；外部 AbortSignal 透传，本地超时抛带名字的错误，
// 交给 Policy / Engine 的重试链区分对待。

import { toMediaUrl } from '@/api/client'
import type { VffMseDualOffsetInitResult, VffMseDualOffsetPlayResult } from './types'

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
      const err = new Error(`vffmse-do request timeout after ${ms}ms: ${url}`)
      err.name = 'VffMseTimeoutError'
      throw err
    }
    throw e
  }
}

/** 读整数长度头；非法/缺失返回 0。 */
function readBytesHeader(resp: Response, name: string): number {
  const raw = resp.headers.get(name)
  if (raw === null) return 0
  const v = Number.parseInt(raw, 10)
  return Number.isFinite(v) && v > 0 ? v : 0
}

/** 读秒头；缺失/非法返回 -1。 */
function readSecHeader(resp: Response, name: string): number {
  const raw = resp.headers.get(name)
  if (raw === null) return -1
  const v = Number.parseFloat(raw)
  return Number.isFinite(v) && v >= 0 ? v : -1
}

/** 传输层实例：绑定一条流的 base URL 与中止信号。 */
export class VffMseDualOffsetTransport {
  private readonly base: string

  constructor(
    baseURL: string,
    private readonly signal: AbortSignal,
  ) {
    this.base = toMediaUrl(baseURL)
  }

  /** 取双轨 init 段（[videoInit][audioInit]）。 */
  async fetchDualInit(): Promise<VffMseDualOffsetInitResult> {
    const resp = await fetchWithTimeout(`${this.base}/dual_init`, this.signal, INIT_TIMEOUT_MS)
    if (!resp.ok) throw new Error(`vffmse-do init HTTP ${resp.status}`)
    const body = new Uint8Array(await resp.arrayBuffer())
    const vBytes = readBytesHeader(resp, 'X-Video-Bytes')
    const aBytes = readBytesHeader(resp, 'X-Audio-Bytes')
    const video = body.subarray(0, Math.min(vBytes, body.byteLength))
    const audio =
      aBytes > 0 ? body.subarray(vBytes, Math.min(vBytes + aBytes, body.byteLength)) : null
    return { video, audio, durationSec: readSecHeader(resp, 'X-Duration-Sec') }
  }

  /**
   * 取一片双轨 moof+mdat。target.tick 为上一片 boundary 关键帧 PTS 原始刻度（≥0 时无损
   * 回传 seek_tick 喂库）；否则用 target.ptsSec 呈现秒（起播/拖拽），后端换算刻度。
   */
  async fetchDualPlay(target: { ptsSec: number; tick: number }): Promise<VffMseDualOffsetPlayResult> {
    const tick = Number.isFinite(target.tick) && target.tick >= 0 ? Math.floor(target.tick) : -1
    const sec = Number.isFinite(target.ptsSec) && target.ptsSec > 0 ? target.ptsSec : 0
    const query = tick >= 0 ? `seek_tick=${tick}` : `seek_pts=${encodeURIComponent(sec)}`
    const resp = await fetchWithTimeout(
      `${this.base}/dual_play?${query}`,
      this.signal,
      PLAY_TIMEOUT_MS,
    )
    if (!resp.ok) throw new Error(`vffmse-do play @${sec.toFixed(2)}s HTTP ${resp.status}`)
    const body = new Uint8Array(await resp.arrayBuffer())

    const vBytes = readBytesHeader(resp, 'X-Video-Bytes')
    const aBytes = readBytesHeader(resp, 'X-Audio-Bytes')
    const video = body.subarray(0, Math.min(vBytes, body.byteLength))
    const audio =
      aBytes > 0 ? body.subarray(vBytes, Math.min(vBytes + aBytes, body.byteLength)) : null

    return {
      video,
      audio,
      videoStartDtsSec: readSecHeader(resp, 'X-Video-Start-Dts-Sec'),
      audioStartDtsSec: readSecHeader(resp, 'X-Audio-Start-Dts-Sec'),
      nextKeyPtsSec: readSecHeader(resp, 'X-Next-Key-Pts-Sec'),
      nextKeyPtsTick: (() => {
        const raw = resp.headers.get('X-Next-Key-Pts-Tick')
        if (raw === null) return -1
        const v = Number.parseInt(raw, 10)
        return Number.isFinite(v) && v >= 0 ? v : -1
      })(),
    }
  }
}
