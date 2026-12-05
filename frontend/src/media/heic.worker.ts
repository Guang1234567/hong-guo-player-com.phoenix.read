// Dedicated Web Worker for decoding HEIC/HEIF cover images directly from CDN
// using libheif-js WASM, keeping both server CPU/bandwidth and UI main thread at zero load.

// @ts-ignore - ESM bundle ships embedded WASM without ts declarations
import libheifFactory from 'libheif-js/libheif-wasm/libheif-bundle.mjs'

let libheifPromise: Promise<any> | null = null

function getLibheif(): Promise<any> {
  if (!libheifPromise) {
    libheifPromise = Promise.resolve(
      typeof libheifFactory === 'function' ? libheifFactory() : libheifFactory,
    )
  }
  return libheifPromise
}

function isHeicBytes(u8: Uint8Array, ct: string): boolean {
  if (ct.includes('heic') || ct.includes('heif')) return true
  if (u8.byteLength >= 12) {
    const ftyp = String.fromCharCode(u8[4], u8[5], u8[6], u8[7])
    if (ftyp === 'ftyp') {
      const brand = String.fromCharCode(u8[8], u8[9], u8[10], u8[11]).toLowerCase()
      return ['heic', 'heix', 'hevc', 'hevx', 'mif1', 'msf1', 'heif'].includes(brand)
    }
  }
  return false
}

self.onmessage = async (e: MessageEvent<{ id: number; url: string }>) => {
  const { id, url } = e.data
  try {
    const resp = await fetch(url, { mode: 'cors' })
    if (!resp.ok) {
      throw new Error(`HTTP ${resp.status}`)
    }
    const ct = (resp.headers.get('Content-Type') || '').toLowerCase()
    const buf = new Uint8Array(await resp.arrayBuffer())

    // Already browser-native JPEG/PNG/WebP
    if (!isHeicBytes(buf, ct)) {
      const blob = new Blob([buf], { type: ct || 'image/jpeg' })
      self.postMessage({ id, ok: true, blob })
      return
    }

    const libheif = await getLibheif()
    const decoder = new libheif.HeifDecoder()
    const images = decoder.decode(buf)
    if (!images || !images.length) {
      throw new Error('No image frames in HEIC')
    }
    const img = images[0]
    const width = img.get_width()
    const height = img.get_height()
    const rgba = new Uint8ClampedArray(width * height * 4)

    await new Promise<void>((resolve, reject) => {
      img.display({ data: rgba, width, height }, (displayData: any) => {
        if (!displayData) reject(new Error('HEIF display failed'))
        else resolve()
      })
    })
    if (typeof img.free === 'function') {
      try {
        img.free()
      } catch {
        // ignore
      }
    }

    if (typeof OffscreenCanvas !== 'undefined') {
      const canvas = new OffscreenCanvas(width, height)
      const ctx = canvas.getContext('2d')
      if (!ctx) throw new Error('OffscreenCanvas 2d unavailable')
      ctx.putImageData(new ImageData(rgba, width, height), 0, 0)
      const blob = await canvas.convertToBlob({ type: 'image/jpeg', quality: 0.85 })
      self.postMessage({ id, ok: true, blob })
      return
    }

    // Fallback transfer raw RGBA to main thread for browsers without OffscreenCanvas
    ;(self as any).postMessage({ id, ok: true, rgba: rgba.buffer, width, height }, [rgba.buffer])
  } catch (err: any) {
    self.postMessage({ id, ok: false, error: err?.message || String(err) })
  }
}
