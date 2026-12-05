// Main-thread coordinator for client-side HEIC decoding with worker pool + LRU Blob URL cache.

interface PendingJob {
  resolve: (url: string) => void
  reject: (err: Error) => void
}

const MAX_CACHE = 400
const WORKER_COUNT = (() => {
  if (typeof navigator === 'undefined') return 2
  const ua = navigator.userAgent || ''
  const isMobile = /Android|iPhone|iPad|iPod|Mobile/i.test(ua)
  if (isMobile) return 2
  const cores = navigator.hardwareConcurrency || 4
  return Math.min(4, Math.max(2, cores >= 4 ? 4 : 2))
})()

const blobCache = new Map<string, string>()
const inflight = new Map<string, Promise<string>>()
const pending = new Map<number, PendingJob>()

let workers: Worker[] | null = null
let rrIndex = 0
let nextJobId = 1

function cacheKeyOf(rawUrl: string): string {
  try {
    const u = new URL(rawUrl)
    return `${u.host.toLowerCase()}${u.pathname}`
  } catch {
    return rawUrl
  }
}

export function isLikelyHeicUrl(rawUrl: string): boolean {
  try {
    const p = new URL(rawUrl).pathname.toLowerCase()
    return p.endsWith('.heic') || p.endsWith('.heif')
  } catch {
    return /\.hei[cf](?:$|\?)/i.test(rawUrl)
  }
}

function rgbaToBlobUrl(buf: ArrayBuffer, width: number, height: number): Promise<string> {
  return new Promise((resolve, reject) => {
    const canvas = document.createElement('canvas')
    canvas.width = width
    canvas.height = height
    const ctx = canvas.getContext('2d')
    if (!ctx) {
      reject(new Error('Canvas 2d unavailable'))
      return
    }
    ctx.putImageData(new ImageData(new Uint8ClampedArray(buf), width, height), 0, 0)
    canvas.toBlob(
      (blob) => {
        if (!blob) reject(new Error('toBlob failed'))
        else resolve(URL.createObjectURL(blob))
      },
      'image/jpeg',
      0.85,
    )
  })
}

function getWorker(): Worker {
  if (!workers) {
    workers = []
    for (let i = 0; i < WORKER_COUNT; i++) {
      const w = new Worker(new URL('./heic.worker.ts', import.meta.url), { type: 'module' })
      w.onmessage = async (e: MessageEvent<any>) => {
        const msg = e.data
        const job = pending.get(msg.id)
        if (!job) return
        pending.delete(msg.id)
        if (!msg.ok) {
          job.reject(new Error(msg.error || 'HEIC decode failed'))
          return
        }
        try {
          if (msg.blob instanceof Blob) {
            job.resolve(URL.createObjectURL(msg.blob))
          } else if (msg.rgba instanceof ArrayBuffer) {
            job.resolve(await rgbaToBlobUrl(msg.rgba, msg.width, msg.height))
          } else {
            job.reject(new Error('Unexpected worker output'))
          }
        } catch (err: any) {
          job.reject(err instanceof Error ? err : new Error(String(err)))
        }
      }
      w.onerror = () => {
        // Individual jobs time out or fail via fallback
      }
      workers.push(w)
    }
  }
  const w = workers[rrIndex % workers.length]
  rrIndex++
  return w
}

function putCache(key: string, blobUrl: string) {
  if (blobCache.has(key)) {
    blobCache.delete(key)
  }
  blobCache.set(key, blobUrl)
  while (blobCache.size > MAX_CACHE) {
    const oldest = blobCache.keys().next().value
    if (!oldest) break
    const oldUrl = blobCache.get(oldest)
    blobCache.delete(oldest)
    if (oldUrl) URL.revokeObjectURL(oldUrl)
  }
}

/**
 * Synchronously checks if a cover URL is already decoded in memory (or natively renderable).
 * Avoids any placeholder flash when swapping pre-decoded batches.
 */
export function getCachedCoverUrl(rawUrl?: string): string {
  if (!rawUrl) return ''
  if (!/^https?:\/\//i.test(rawUrl)) return rawUrl
  if (!isLikelyHeicUrl(rawUrl)) return rawUrl
  const key = cacheKeyOf(rawUrl)
  const hit = blobCache.get(key)
  if (hit) {
    blobCache.delete(key)
    blobCache.set(key, hit)
    return hit
  }
  return ''
}

/**
 * Low-priority background prefetch & HEIC pre-decoding for upcoming batch posters,
 * so clicking "换一批" displays crisp posters with zero decode wait.
 */
export function prefetchCoverUrls(urls: (string | undefined)[], limit = 12) {
  const unique: string[] = []
  const seen = new Set<string>()
  for (const u of urls) {
    if (!u || seen.has(u)) continue
    seen.add(u)
    if (!isLikelyHeicUrl(u)) continue
    if (blobCache.has(cacheKeyOf(u)) || inflight.has(cacheKeyOf(u))) continue
    unique.push(u)
    if (unique.length >= limit) break
  }
  if (!unique.length) return

  // Stagger slightly so visible first-screen posters always decode first
  let idx = 0
  const pump = () => {
    if (idx >= unique.length) return
    const batch = unique.slice(idx, idx + 2)
    idx += batch.length
    Promise.allSettled(batch.map((u) => resolveCoverUrl(u))).then(() => {
      if (idx < unique.length) {
        setTimeout(pump, 60)
      }
    })
  }
  setTimeout(pump, 250)
}

/**
 * Resolves any upstream poster/avatar URL into a browser-renderable image URL
 * entirely on the client side (direct CDN fetch + libheif WASM worker for HEIC).
 * Automatically falls back to /api/img if client decoding fails.
 */
export async function resolveCoverUrl(rawUrl?: string): Promise<string> {
  if (!rawUrl) return ''
  if (!/^https?:\/\//i.test(rawUrl)) return rawUrl

  // Non-HEIC images (JPEG/PNG/WebP) load directly from CDN with zero decoding overhead
  if (!isLikelyHeicUrl(rawUrl)) {
    return rawUrl
  }

  const key = cacheKeyOf(rawUrl)
  const hit = blobCache.get(key)
  if (hit) {
    // Refresh LRU order
    blobCache.delete(key)
    blobCache.set(key, hit)
    return hit
  }

  const existing = inflight.get(key)
  if (existing) return existing

  const promise = new Promise<string>((resolve) => {
    const id = nextJobId++
    const timer = setTimeout(() => {
      if (pending.has(id)) {
        pending.delete(id)
        resolve(`/api/img?url=${encodeURIComponent(rawUrl)}`)
      }
    }, 12_000)

    pending.set(id, {
      resolve: (blobUrl) => {
        clearTimeout(timer)
        putCache(key, blobUrl)
        resolve(blobUrl)
      },
      reject: () => {
        clearTimeout(timer)
        // Graceful fallback to server proxy if client WASM fails on an edge image
        resolve(`/api/img?url=${encodeURIComponent(rawUrl)}`)
      },
    })

    try {
      getWorker().postMessage({ id, url: rawUrl })
    } catch {
      clearTimeout(timer)
      pending.delete(id)
      resolve(`/api/img?url=${encodeURIComponent(rawUrl)}`)
    }
  }).finally(() => {
    inflight.delete(key)
  })

  inflight.set(key, promise)
  return promise
}
