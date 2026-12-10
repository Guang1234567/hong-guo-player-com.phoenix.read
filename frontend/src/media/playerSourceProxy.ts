import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import {
    type SessionContext,
} from './playerSession'

import {
    createEngineAdapter,
    ContainerManifest,
    RETRY_BACKOFF_MS,
    sleep,
    type EngineAdapter,
} from './playerSource'

// --- proxy 适配器：后端代理 fMP4 双轨接口 ----------------------------------

/** 各阶段请求独立超时（毫秒）：后端 hang 住时泵不至于永久卡在 await。 */
const MANIFEST_TIMEOUT_MS = 8000
const INIT_TIMEOUT_MS = 8000
const FRAG_TIMEOUT_MS = 12000
/** manifest 首拉失败后的追加重试次数：吸收偶发网络抖动，避免一次抖动就退 legacy 整流。 */
const MANIFEST_RETRIES = 2

/**
 * 带独立超时的 fetch。外部 ctx.signal 取消（seek / 销毁）仍透传原始 AbortError；
 * 本地超时抛 `ProxyTimeoutError`，交给段重试链计入失败，而不是被当成 seek 取消静默 break。
 */
async function fetchWithTimeout(
    url: string,
    external: AbortSignal,
    ms: number,
): Promise<Response> {
    const ctrl = new AbortController()
    const timer = setTimeout(() => ctrl.abort(), ms)
    const onExternalAbort = () => ctrl.abort()
    if (external.aborted) ctrl.abort()
    else external.addEventListener('abort', onExternalAbort, { once: true })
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
            const err = new Error(`proxy request timeout after ${ms}ms: ${url}`)
            err.name = 'ProxyTimeoutError'
            throw err
        }
        throw e
    }
}

/** 代理 MSE 资格判定：MSE 可用、有 mse_url、编码可播、非独立音轨、后端未标记不可代理。 */
export function canAttemptProxy(stream: StreamOption): boolean {
    if (typeof MediaSource === 'undefined') return false
    if (!stream.mse_url) return false
    if (isUnsupportedCodec(stream.codec)) return false
    if (stream.has_separate_audio) return false
    // 与 streamPlayable 口径一致：后端显式标记不可代理时不走 proxy MSE
    if (stream.proxy_supported === false) return false
    return true
}

/**
 * 后端代理流适配器工厂：双 SourceBuffer（视频 / 音频独立追加），22s 滑动窗口 + 35s 前缓冲淘汰、
 * pendingSeek 延迟定位、seekToken 取消在途、退避重试；后端按段回源密文并在内存逐样本
 * CENC-AES-CTR 解密后重封装为 fMP4，浏览器只挂 SB 与追加。无分片表时回退整条 fMP4 reader，
 * 走合并 SB 追加。
 */
export function createProxyAdapter(ctx: SessionContext): EngineAdapter {
    const baseURL = ctx.stream.mse_url!

    // --- 获取方法（↔ ServeMSE*） -------------------------------------------

    /** ↔ ServeMSEManifest：拉取服务端双轨分片清单；有限重试后仍不可用再返回 streaming 回退标记。 */
    async function fetchManifest(): Promise<ContainerManifest> {
        let lastErr: unknown
        for (let attempt = 0; attempt <= MANIFEST_RETRIES; attempt++) {
            if (ctx.destroyed) break
            try {
                const resp = await fetchWithTimeout(`${baseURL}/manifest`, ctx.signal, MANIFEST_TIMEOUT_MS)
                if (!resp.ok) throw new Error(`proxy manifest HTTP ${resp.status}`)
                return (await resp.json()) as ContainerManifest
            } catch (e) {
                lastErr = e
                if (ctx.destroyed || (e as Error)?.name === 'AbortError') break
                if (attempt < MANIFEST_RETRIES) {
                    await sleep(RETRY_BACKOFF_MS * (attempt + 1))
                }
            }
        }
        // 重试仍失败：保留 legacy 整流回退避免白屏；偶发抖动已被上列重试吸收。
        console.log(`[proxy-manifest] unavailable, fall back to legacy stream: ${lastErr instanceof Error ? lastErr.message : String(lastErr)}`)
        return { streaming: true }
    }

    /** ↔ ServeMSEInit：取指定轨道的 fMP4 初始化段（ftyp+moov）。 */
    async function fetchInit(track: 'video' | 'audio'): Promise<Uint8Array> {
        const resp = await fetchWithTimeout(`${baseURL}/init?track=${track}`, ctx.signal, INIT_TIMEOUT_MS)
        if (!resp.ok) throw new Error(`proxy init ${track} HTTP ${resp.status}`)
        return new Uint8Array(await resp.arrayBuffer())
    }

    /** ↔ ServeMSEFrag：取指定轨道第 index 个 moof+mdat 分片。 */
    async function fetchFrag(track: 'video' | 'audio', index: number): Promise<Uint8Array> {
        const resp = await fetchWithTimeout(`${baseURL}/frag/${index}?track=${track}`, ctx.signal, FRAG_TIMEOUT_MS)
        if (!resp.ok) throw new Error(`proxy fragment ${track}#${index} HTTP ${resp.status}`)
        return new Uint8Array(await resp.arrayBuffer())
    }

    /** ↔ ServeMSEStream：整条 fMP4 回退流（无分片表时由 reader 逐块追加）；长流不设独立超时。 */
    async function fetchStream(): Promise<ReadableStream<Uint8Array>> {
        const resp = await fetch(baseURL, { signal: ctx.signal })
        if (!resp.ok || !resp.body) throw new Error(`Proxy MSE HTTP ${resp.status}`)
        return resp.body
    }

    return createEngineAdapter(
        ctx,
        {
            mode: 'proxy',
            canAttempt: canAttemptProxy,
            fetchManifest,
            fetchInit,
            fetchFrag,
            fetchStream,
        }
    )
}
