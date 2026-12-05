// AES-128-CTR decryptor for ISO/IEC 23001-7 (cenc) MP4 samples.
// Uses hardware-accelerated WebCrypto (crypto.subtle) whenever available (HTTPS / localhost),
// and transparently falls back to a fast pure-JS AES-128-CTR implementation on plain HTTP hosts.

export interface SubsampleRange {
  clear: number
  encrypted: number
}

export interface CencDecryptor {
  decrypt(data: Uint8Array, iv: Uint8Array, subsamples?: SubsampleRange[]): Promise<Uint8Array>
}

export function hexToBytes(hex: string): Uint8Array {
  const clean = hex.trim()
  const out = new Uint8Array(clean.length / 2)
  for (let i = 0; i < out.length; i++) {
    out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16)
  }
  return out
}

function buildCounter16(iv: Uint8Array): Uint8Array<ArrayBuffer> {
  const ctr = new Uint8Array(new ArrayBuffer(16))
  ctr.set(iv.subarray(0, Math.min(16, iv.length)), 0)
  return ctr
}

function toArrayBufferView(u8: Uint8Array): Uint8Array<ArrayBuffer> {
  const copy = new Uint8Array(new ArrayBuffer(u8.byteLength))
  copy.set(u8)
  return copy
}

export async function createCencDecryptor(keyHex: string): Promise<CencDecryptor> {
  const keyBytes = hexToBytes(keyHex)
  if (keyBytes.length !== 16) {
    throw new Error(`Invalid AES-128 key length: ${keyBytes.length}`)
  }

  // Prefer native WebCrypto (AES-NI accelerated) when available in secure contexts
  if (typeof crypto !== 'undefined' && crypto.subtle) {
    try {
      const cryptoKey = await crypto.subtle.importKey('raw', toArrayBufferView(keyBytes), { name: 'AES-CTR' }, false, [
        'decrypt',
      ])
      return {
        async decrypt(data: Uint8Array, iv: Uint8Array, subsamples?: SubsampleRange[]): Promise<Uint8Array> {
          if (!iv || iv.length === 0) return data
          const counter = buildCounter16(iv)
          if (!subsamples || subsamples.length === 0) {
            const plain = await crypto.subtle.decrypt(
              { name: 'AES-CTR', counter, length: 64 },
              cryptoKey,
              toArrayBufferView(data),
            )
            return new Uint8Array(plain)
          }
          // CENC subsample encryption: concatenate all encrypted slices so CTR keystream is continuous
          let encTotal = 0
          for (const s of subsamples) encTotal += s.encrypted
          if (encTotal === 0) return data
          const encBuf = new Uint8Array(new ArrayBuffer(encTotal))
          let srcOff = 0
          let encOff = 0
          for (const s of subsamples) {
            srcOff += s.clear
            if (s.encrypted > 0) {
              encBuf.set(data.subarray(srcOff, srcOff + s.encrypted), encOff)
              srcOff += s.encrypted
              encOff += s.encrypted
            }
          }
          const decBuf = new Uint8Array(
            await crypto.subtle.decrypt({ name: 'AES-CTR', counter, length: 64 }, cryptoKey, encBuf),
          )
          const out = new Uint8Array(data.length)
          srcOff = 0
          encOff = 0
          for (const s of subsamples) {
            if (s.clear > 0) {
              out.set(data.subarray(srcOff, srcOff + s.clear), srcOff)
              srcOff += s.clear
            }
            if (s.encrypted > 0) {
              out.set(decBuf.subarray(encOff, encOff + s.encrypted), srcOff)
              srcOff += s.encrypted
              encOff += s.encrypted
            }
          }
          return out
        },
      }
    } catch {
      // Fall through to pure JS AES-128-CTR
    }
  }

  // Pure JS AES-128-CTR fallback (works on non-HTTPS LAN/VPS http://IP:8080!)
  const rk = expandAES128Key(keyBytes)
  return {
    async decrypt(data: Uint8Array, iv: Uint8Array, subsamples?: SubsampleRange[]): Promise<Uint8Array> {
      if (!iv || iv.length === 0) return data
      const counter = buildCounter16(iv)
      const out = new Uint8Array(data.length)
      const block = new Uint8Array(16)

      if (!subsamples || subsamples.length === 0) {
        xorCtrStream(rk, counter, block, data, 0, out, 0, data.length, 0)
        return out
      }

      let srcOff = 0
      let keystreamPos = 0
      for (const s of subsamples) {
        if (s.clear > 0) {
          out.set(data.subarray(srcOff, srcOff + s.clear), srcOff)
          srcOff += s.clear
        }
        if (s.encrypted > 0) {
          keystreamPos = xorCtrStream(rk, counter, block, data, srcOff, out, srcOff, s.encrypted, keystreamPos)
          srcOff += s.encrypted
        }
      }
      return out
    },
  }
}

// --- Compact FIPS-197 AES-128-CTR ---

const SBOX = new Uint8Array([
  0x63, 0x7c, 0x77, 0x7b, 0xf2, 0x6b, 0x6f, 0xc5, 0x30, 0x01, 0x67, 0x2b, 0xfe, 0xd7, 0xab, 0x76, 0xca, 0x82, 0xc9,
  0x7d, 0xfa, 0x59, 0x47, 0xf0, 0xad, 0xd4, 0xa2, 0xaf, 0x9c, 0xa4, 0x72, 0xc0, 0xb7, 0xfd, 0x93, 0x26, 0x36, 0x3f,
  0xf7, 0xcc, 0x34, 0xa5, 0xe5, 0xf1, 0x71, 0xd8, 0x31, 0x15, 0x04, 0xc7, 0x23, 0xc3, 0x18, 0x96, 0x05, 0x9a, 0x07,
  0x12, 0x80, 0xe2, 0xeb, 0x27, 0xb2, 0x75, 0x09, 0x83, 0x2c, 0x1a, 0x1b, 0x6e, 0x5a, 0xa0, 0x52, 0x3b, 0xd6, 0xb3,
  0x29, 0xe3, 0x2f, 0x84, 0x53, 0xd1, 0x00, 0xed, 0x20, 0xfc, 0xb1, 0x5b, 0x6a, 0xcb, 0xbe, 0x39, 0x4a, 0x4c, 0x58,
  0xcf, 0xd0, 0xef, 0xaa, 0xfb, 0x43, 0x4d, 0x33, 0x85, 0x45, 0xf9, 0x02, 0x7f, 0x50, 0x3c, 0x9f, 0xa8, 0x51, 0xa3,
  0x40, 0x8f, 0x92, 0x9d, 0x38, 0xf5, 0xbc, 0xb6, 0xda, 0x21, 0x10, 0xff, 0xf3, 0xd2, 0xcd, 0x0c, 0x13, 0xec, 0x5f,
  0x97, 0x44, 0x17, 0xc4, 0xa7, 0x7e, 0x3d, 0x64, 0x5d, 0x19, 0x73, 0x60, 0x81, 0x4f, 0xdc, 0x22, 0x2a, 0x90, 0x88,
  0x46, 0xee, 0xb8, 0x14, 0xde, 0x5e, 0x0b, 0xdb, 0xe0, 0x32, 0x3a, 0x0a, 0x49, 0x06, 0x24, 0x5c, 0xc2, 0xd3, 0xac,
  0x62, 0x91, 0x95, 0xe4, 0x79, 0xe7, 0xc8, 0x37, 0x6d, 0x8d, 0xd5, 0x4e, 0xa9, 0x6c, 0x56, 0xf4, 0xea, 0x65, 0x7a,
  0xae, 0x08, 0xba, 0x78, 0x25, 0x2e, 0x1c, 0xa6, 0xb4, 0xc6, 0xe8, 0xdd, 0x74, 0x1f, 0x4b, 0xbd, 0x8b, 0x8a, 0x70,
  0x3e, 0xb5, 0x66, 0x48, 0x03, 0xf6, 0x0e, 0x61, 0x35, 0x57, 0xb9, 0x86, 0xc1, 0x1d, 0x9e, 0xe1, 0xf8, 0x98, 0x11,
  0x69, 0xd9, 0x8e, 0x94, 0x9b, 0x1e, 0x87, 0xe9, 0xce, 0x55, 0x28, 0xdf, 0x8c, 0xa1, 0x89, 0x0d, 0xbf, 0xe6, 0x42,
  0x68, 0x41, 0x99, 0x2d, 0x0f, 0xb0, 0x54, 0xbb, 0x16,
])

const RCON = new Uint8Array([0x00, 0x01, 0x02, 0x04, 0x08, 0x10, 0x20, 0x40, 0x80, 0x1b, 0x36])

function xtime(a: number): number {
  return ((a << 1) ^ (a & 0x80 ? 0x1b : 0)) & 0xff
}

function expandAES128Key(key: Uint8Array): Uint8Array {
  const rk = new Uint8Array(176)
  rk.set(key, 0)
  let bytes = 16
  let r = 1
  while (bytes < 176) {
    let t0 = rk[bytes - 4]
    let t1 = rk[bytes - 3]
    let t2 = rk[bytes - 2]
    let t3 = rk[bytes - 1]
    if (bytes % 16 === 0) {
      const tmp = t0
      t0 = SBOX[t1] ^ RCON[r++]
      t1 = SBOX[t2]
      t2 = SBOX[t3]
      t3 = SBOX[tmp]
    }
    rk[bytes] = rk[bytes - 16] ^ t0
    rk[bytes + 1] = rk[bytes - 15] ^ t1
    rk[bytes + 2] = rk[bytes - 14] ^ t2
    rk[bytes + 3] = rk[bytes - 13] ^ t3
    bytes += 4
  }
  return rk
}

function aes128EncryptBlock(rk: Uint8Array, input: Uint8Array, out: Uint8Array) {
  let s0 = input[0] ^ rk[0],
    s1 = input[1] ^ rk[1],
    s2 = input[2] ^ rk[2],
    s3 = input[3] ^ rk[3],
    s4 = input[4] ^ rk[4],
    s5 = input[5] ^ rk[5],
    s6 = input[6] ^ rk[6],
    s7 = input[7] ^ rk[7],
    s8 = input[8] ^ rk[8],
    s9 = input[9] ^ rk[9],
    s10 = input[10] ^ rk[10],
    s11 = input[11] ^ rk[11],
    s12 = input[12] ^ rk[12],
    s13 = input[13] ^ rk[13],
    s14 = input[14] ^ rk[14],
    s15 = input[15] ^ rk[15]

  for (let round = 1; round <= 9; round++) {
    const o = round * 16
    const a0 = SBOX[s0],
      a1 = SBOX[s5],
      a2 = SBOX[s10],
      a3 = SBOX[s15]
    const a4 = SBOX[s4],
      a5 = SBOX[s9],
      a6 = SBOX[s14],
      a7 = SBOX[s3]
    const a8 = SBOX[s8],
      a9 = SBOX[s13],
      a10 = SBOX[s2],
      a11 = SBOX[s7]
    const a12 = SBOX[s12],
      a13 = SBOX[s1],
      a14 = SBOX[s6],
      a15 = SBOX[s11]

    let t = a0 ^ a1 ^ a2 ^ a3
    s0 = a0 ^ t ^ xtime(a0 ^ a1) ^ rk[o]
    s1 = a1 ^ t ^ xtime(a1 ^ a2) ^ rk[o + 1]
    s2 = a2 ^ t ^ xtime(a2 ^ a3) ^ rk[o + 2]
    s3 = a3 ^ t ^ xtime(a3 ^ a0) ^ rk[o + 3]

    t = a4 ^ a5 ^ a6 ^ a7
    s4 = a4 ^ t ^ xtime(a4 ^ a5) ^ rk[o + 4]
    s5 = a5 ^ t ^ xtime(a5 ^ a6) ^ rk[o + 5]
    s6 = a6 ^ t ^ xtime(a6 ^ a7) ^ rk[o + 6]
    s7 = a7 ^ t ^ xtime(a7 ^ a4) ^ rk[o + 7]

    t = a8 ^ a9 ^ a10 ^ a11
    s8 = a8 ^ t ^ xtime(a8 ^ a9) ^ rk[o + 8]
    s9 = a9 ^ t ^ xtime(a9 ^ a10) ^ rk[o + 9]
    s10 = a10 ^ t ^ xtime(a10 ^ a11) ^ rk[o + 10]
    s11 = a11 ^ t ^ xtime(a11 ^ a8) ^ rk[o + 11]

    t = a12 ^ a13 ^ a14 ^ a15
    s12 = a12 ^ t ^ xtime(a12 ^ a13) ^ rk[o + 12]
    s13 = a13 ^ t ^ xtime(a13 ^ a14) ^ rk[o + 13]
    s14 = a14 ^ t ^ xtime(a14 ^ a15) ^ rk[o + 14]
    s15 = a15 ^ t ^ xtime(a15 ^ a12) ^ rk[o + 15]
  }

  const o = 160
  out[0] = SBOX[s0] ^ rk[o]
  out[1] = SBOX[s5] ^ rk[o + 1]
  out[2] = SBOX[s10] ^ rk[o + 2]
  out[3] = SBOX[s15] ^ rk[o + 3]
  out[4] = SBOX[s4] ^ rk[o + 4]
  out[5] = SBOX[s9] ^ rk[o + 5]
  out[6] = SBOX[s14] ^ rk[o + 6]
  out[7] = SBOX[s3] ^ rk[o + 7]
  out[8] = SBOX[s8] ^ rk[o + 8]
  out[9] = SBOX[s13] ^ rk[o + 9]
  out[10] = SBOX[s2] ^ rk[o + 10]
  out[11] = SBOX[s7] ^ rk[o + 11]
  out[12] = SBOX[s12] ^ rk[o + 12]
  out[13] = SBOX[s1] ^ rk[o + 13]
  out[14] = SBOX[s6] ^ rk[o + 14]
  out[15] = SBOX[s11] ^ rk[o + 15]
}

function incrementCounter64(counter: Uint8Array) {
  for (let i = 15; i >= 8; i--) {
    counter[i] = (counter[i] + 1) & 0xff
    if (counter[i] !== 0) break
  }
}

function xorCtrStream(
  rk: Uint8Array,
  counter: Uint8Array,
  block: Uint8Array,
  src: Uint8Array,
  srcOff: number,
  dst: Uint8Array,
  dstOff: number,
  len: number,
  blockPos: number,
): number {
  let pos = blockPos
  for (let i = 0; i < len; i++) {
    if (pos === 0) {
      aes128EncryptBlock(rk, counter, block)
      incrementCounter64(counter)
    }
    dst[dstOff + i] = src[srcOff + i] ^ block[pos]
    pos = (pos + 1) & 15
  }
  return pos
}
