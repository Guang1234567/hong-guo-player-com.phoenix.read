// Lightweight zero-dependency ISO BMFF (MP4) parser & clear fMP4 muxer
// tailored for cenc-aes-ctr single-file MP4 streams (HEVC/AVC + AAC).

import type { SubsampleRange } from './aesCtr'

export interface Mp4Sample {
  index: number
  offset: number
  size: number
  dts: number
  ctsOffset: number
  duration: number
  isSync: boolean
  iv?: Uint8Array
  subsamples?: SubsampleRange[]
}

export interface ParsedTrack {
  id: number
  type: 'video' | 'audio'
  timescale: number
  duration: number
  mimeCodec: string
  encrypted: boolean
  ivSize: number
  tkhdBox: Uint8Array
  mdhdBox: Uint8Array
  hdlrBox: Uint8Array
  mediaHeaderBox: Uint8Array // vmhd or smhd
  cleanStsdBox: Uint8Array
  samples: Mp4Sample[]
}

export interface GopSegment {
  index: number
  startSec: number
  endSec: number
  videoStart: number
  videoEnd: number // exclusive
  audioStart: number
  audioEnd: number // exclusive
  minByte: number
  maxByte: number // inclusive
}

export interface ParsedMp4 {
  durationSec: number
  mvhdTimescale: number
  videoTrack: ParsedTrack | null
  audioTrack: ParsedTrack | null
  segments: GopSegment[]
}

interface BoxView {
  type: string
  start: number
  headerSize: number
  size: number
  bodyStart: number
  end: number
}

function readU32(buf: Uint8Array, off: number): number {
  return (
    ((buf[off] << 24) | (buf[off + 1] << 16) | (buf[off + 2] << 8) | buf[off + 3]) >>> 0
  )
}

function readI32(buf: Uint8Array, off: number): number {
  return (buf[off] << 24) | (buf[off + 1] << 16) | (buf[off + 2] << 8) | buf[off + 3]
}

function readU16(buf: Uint8Array, off: number): number {
  return (buf[off] << 8) | buf[off + 1]
}

function readU64(buf: Uint8Array, off: number): number {
  const hi = readU32(buf, off)
  const lo = readU32(buf, off + 4)
  return hi * 4294967296 + lo
}

function readType(buf: Uint8Array, off: number): string {
  return String.fromCharCode(buf[off], buf[off + 1], buf[off + 2], buf[off + 3])
}

function writeU32(buf: Uint8Array, off: number, val: number) {
  buf[off] = (val >>> 24) & 0xff
  buf[off + 1] = (val >>> 16) & 0xff
  buf[off + 2] = (val >>> 8) & 0xff
  buf[off + 3] = val & 0xff
}

function writeI32(buf: Uint8Array, off: number, val: number) {
  buf[off] = (val >> 24) & 0xff
  buf[off + 1] = (val >> 16) & 0xff
  buf[off + 2] = (val >> 8) & 0xff
  buf[off + 3] = val & 0xff
}

function writeU64(buf: Uint8Array, off: number, val: number) {
  const hi = Math.floor(val / 4294967296)
  const lo = val >>> 0
  writeU32(buf, off, hi)
  writeU32(buf, off + 4, lo)
}

function concatBytes(parts: Uint8Array[]): Uint8Array {
  let total = 0
  for (const p of parts) total += p.byteLength
  const out = new Uint8Array(total)
  let off = 0
  for (const p of parts) {
    out.set(p, off)
    off += p.byteLength
  }
  return out
}

function makeBox(type: string, ...children: Uint8Array[]): Uint8Array {
  let bodyLen = 0
  for (const c of children) bodyLen += c.byteLength
  const out = new Uint8Array(8 + bodyLen)
  writeU32(out, 0, out.byteLength)
  out[4] = type.charCodeAt(0)
  out[5] = type.charCodeAt(1)
  out[6] = type.charCodeAt(2)
  out[7] = type.charCodeAt(3)
  let off = 8
  for (const c of children) {
    out.set(c, off)
    off += c.byteLength
  }
  return out
}

function makeFullBox(type: string, version: number, flags: number, ...children: Uint8Array[]): Uint8Array {
  const vf = new Uint8Array(4)
  vf[0] = version & 0xff
  vf[1] = (flags >>> 16) & 0xff
  vf[2] = (flags >>> 8) & 0xff
  vf[3] = flags & 0xff
  return makeBox(type, vf, ...children)
}

function iterBoxes(buf: Uint8Array, start: number, end: number): BoxView[] {
  const boxes: BoxView[] = []
  let pos = start
  while (pos + 8 <= end) {
    let size = readU32(buf, pos)
    const type = readType(buf, pos + 4)
    let headerSize = 8
    if (size === 1) {
      if (pos + 16 > end) break
      size = readU64(buf, pos + 8)
      headerSize = 16
    } else if (size === 0) {
      size = end - pos
    }
    if (size < headerSize || pos + size > end) break
    boxes.push({
      type,
      start: pos,
      headerSize,
      size,
      bodyStart: pos + headerSize,
      end: pos + size,
    })
    pos += size
  }
  return boxes
}

function findBox(buf: Uint8Array, start: number, end: number, type: string): BoxView | null {
  for (const b of iterBoxes(buf, start, end)) {
    if (b.type === type) return b
  }
  return null
}

/** Locate the top-level moov box bounds in a leading prefix buffer. */
export function locateMoovBox(prefix: Uint8Array): { start: number; size: number } | null {
  let pos = 0
  while (pos + 8 <= prefix.byteLength) {
    let size = readU32(prefix, pos)
    const type = readType(prefix, pos + 4)
    let headerSize = 8
    if (size === 1) {
      if (pos + 16 > prefix.byteLength) return null
      size = readU64(prefix, pos + 8)
      headerSize = 16
    }
    if (size < headerSize) return null
    if (type === 'moov') {
      return { start: pos, size }
    }
    pos += size
  }
  return null
}

/** Build RFC 6381 HEVC codec string from an hvcC box body (e.g. hvc1.1.6.L120.90). */
function parseHevcCodecString(fourcc: string, body: Uint8Array): string {
  if (body.length < 13) return `${fourcc}.1.6.L93.B0`
  const profileSpace = (body[1] >>> 6) & 0x3
  const tierFlag = (body[1] >>> 5) & 0x1
  const profileIdc = body[1] & 0x1f
  const compat = readU32(body, 2)
  // Reverse 32 bits of general_profile_compatibility_flags per ISO/IEC 14496-15 E.3
  let revCompat = 0
  for (let i = 0; i < 32; i++) {
    revCompat = ((revCompat << 1) | ((compat >>> i) & 1)) >>> 0
  }
  const levelIdc = body[12]
  const spaceStr = ['', 'A', 'B', 'C'][profileSpace] || ''
  const tierChar = tierFlag ? 'H' : 'L'

  // Trim trailing zero constraint indicator bytes (bytes 6..11)
  const constraints: string[] = []
  let lastNonZero = 11
  while (lastNonZero > 6 && body[lastNonZero] === 0) lastNonZero--
  for (let i = 6; i <= lastNonZero; i++) {
    constraints.push(body[i].toString(16).toUpperCase())
  }
  return `${fourcc}.${spaceStr}${profileIdc}.${revCompat.toString(16).toUpperCase()}.${tierChar}${levelIdc}.${constraints.join('.')}`
}

function parseAvcCodecString(body: Uint8Array): string {
  if (body.length < 4) return 'avc1.640028'
  const p = (n: number) => n.toString(16).padStart(2, '0').toUpperCase()
  return `avc1.${p(body[1])}${p(body[2])}${p(body[3])}`
}

function parseAacCodecString(esdsBody: Uint8Array): string {
  // Find DecoderSpecificInfo tag (0x05) inside esds to read audioObjectType (top 5 bits)
  for (let i = 4; i < esdsBody.length - 2; i++) {
    if (esdsBody[i] === 0x05) {
      let pos = i + 1
      while (pos < esdsBody.length && (esdsBody[pos] & 0x80) !== 0) pos++
      pos++ // skip final size byte
      if (pos < esdsBody.length) {
        const objType = (esdsBody[pos] >>> 3) & 0x1f
        if (objType > 0 && objType < 31) {
          return `mp4a.40.${objType}`
        }
      }
      break
    }
  }
  return 'mp4a.40.2'
}

/**
 * Parses the moov box (must be complete in buf[moovStart : moovStart+moovSize])
 * and constructs sample tables + GOP segments ready for on-demand Range fetching.
 */
export function parseMoov(buf: Uint8Array, moovStart: number, moovSize: number): ParsedMp4 {
  const moovEnd = moovStart + moovSize
  const mvhd = findBox(buf, moovStart + 8, moovEnd, 'mvhd')
  let mvhdTimescale = 1000
  let mvhdDuration = 0
  if (mvhd) {
    const ver = buf[mvhd.bodyStart]
    if (ver === 0) {
      mvhdTimescale = readU32(buf, mvhd.bodyStart + 12)
      mvhdDuration = readU32(buf, mvhd.bodyStart + 16)
    } else {
      mvhdTimescale = readU32(buf, mvhd.bodyStart + 20)
      mvhdDuration = readU64(buf, mvhd.bodyStart + 24)
    }
  }

  let videoTrack: ParsedTrack | null = null
  let audioTrack: ParsedTrack | null = null

  for (const trak of iterBoxes(buf, moovStart + 8, moovEnd)) {
    if (trak.type !== 'trak') continue
    const parsed = parseTrack(buf, trak)
    if (!parsed) continue
    if (parsed.type === 'video' && !videoTrack) videoTrack = parsed
    else if (parsed.type === 'audio' && !audioTrack) audioTrack = parsed
  }

  let durationSec = mvhdTimescale > 0 ? mvhdDuration / mvhdTimescale : 0
  if (videoTrack && videoTrack.timescale > 0) {
    durationSec = Math.max(durationSec, videoTrack.duration / videoTrack.timescale)
  }

  const segments = buildGopSegments(videoTrack, audioTrack)
  return { durationSec, mvhdTimescale, videoTrack, audioTrack, segments }
}

function parseTrack(buf: Uint8Array, trak: BoxView): ParsedTrack | null {
  const tkhd = findBox(buf, trak.bodyStart, trak.end, 'tkhd')
  const mdia = findBox(buf, trak.bodyStart, trak.end, 'mdia')
  if (!tkhd || !mdia) return null

  const tkhdVer = buf[tkhd.bodyStart]
  const trackId = tkhdVer === 0 ? readU32(buf, tkhd.bodyStart + 12) : readU32(buf, tkhd.bodyStart + 20)

  const mdhd = findBox(buf, mdia.bodyStart, mdia.end, 'mdhd')
  const hdlr = findBox(buf, mdia.bodyStart, mdia.end, 'hdlr')
  const minf = findBox(buf, mdia.bodyStart, mdia.end, 'minf')
  if (!mdhd || !hdlr || !minf) return null

  const handlerType = readType(buf, hdlr.bodyStart + 8)
  if (handlerType !== 'vide' && handlerType !== 'soun') return null
  const trackType: 'video' | 'audio' = handlerType === 'vide' ? 'video' : 'audio'

  const mdhdVer = buf[mdhd.bodyStart]
  const timescale = mdhdVer === 0 ? readU32(buf, mdhd.bodyStart + 12) : readU32(buf, mdhd.bodyStart + 20)
  const duration = mdhdVer === 0 ? readU32(buf, mdhd.bodyStart + 16) : readU64(buf, mdhd.bodyStart + 24)

  const mediaHeader = findBox(buf, minf.bodyStart, minf.end, trackType === 'video' ? 'vmhd' : 'smhd')
  const stbl = findBox(buf, minf.bodyStart, minf.end, 'stbl')
  if (!mediaHeader || !stbl) return null

  const stsd = findBox(buf, stbl.bodyStart, stbl.end, 'stsd')
  if (!stsd) return null

  // Parse stsd first sample entry, strip sinf, rename encv/enca -> original frma
  const entryStart = stsd.bodyStart + 8
  const entrySize = readU32(buf, entryStart)
  const entryEnd = entryStart + entrySize
  const entryType = readType(buf, entryStart + 4)
  const fixedHeaderLen = trackType === 'video' ? 86 : 36 // includes 8-byte box header
  const childStart = entryStart + fixedHeaderLen

  let origFormat = entryType
  let encrypted = false
  let ivSize = 8
  let mimeCodec = trackType === 'video' ? 'avc1.640028' : 'mp4a.40.2'
  let hvcCBody: Uint8Array | null = null
  let avcCBody: Uint8Array | null = null
  let esdsBody: Uint8Array | null = null

  const cleanChildren: Uint8Array[] = []
  for (const child of iterBoxes(buf, childStart, entryEnd)) {
    if (child.type === 'sinf') {
      encrypted = true
      const frma = findBox(buf, child.bodyStart, child.end, 'frma')
      if (frma) {
        origFormat = readType(buf, frma.bodyStart)
      }
      const schi = findBox(buf, child.bodyStart, child.end, 'schi')
      if (schi) {
        const tenc = findBox(buf, schi.bodyStart, schi.end, 'tenc')
        if (tenc && tenc.end - tenc.bodyStart >= 8) {
          ivSize = buf[tenc.bodyStart + 7] || 8
        }
      }
      continue // drop sinf in clear MSE init segment
    }
    if (child.type === 'hvcC') hvcCBody = buf.subarray(child.bodyStart, child.end)
    if (child.type === 'avcC') avcCBody = buf.subarray(child.bodyStart, child.end)
    if (child.type === 'esds') esdsBody = buf.subarray(child.bodyStart, child.end)
    cleanChildren.push(buf.slice(child.start, child.end))
  }

  // Prefer hvc1 tag for broader MSE compatibility (Chrome/Edge/Safari)
  if (origFormat === 'hev1') origFormat = 'hvc1'
  if (trackType === 'video') {
    if (hvcCBody) mimeCodec = parseHevcCodecString(origFormat, hvcCBody)
    else if (avcCBody) mimeCodec = parseAvcCodecString(avcCBody)
  } else if (esdsBody) {
    mimeCodec = parseAacCodecString(esdsBody)
  }

  // Rebuild clean sample entry + stsd
  const entryFixed = buf.slice(entryStart + 8, childStart)
  const cleanEntry = makeBox(origFormat, entryFixed, ...cleanChildren)
  const entryCount = new Uint8Array(4)
  writeU32(entryCount, 0, 1)
  const cleanStsdBox = makeFullBox('stsd', 0, 0, entryCount, cleanEntry)

  // Parse sample tables
  const stsz = findBox(buf, stbl.bodyStart, stbl.end, 'stsz')
  const stts = findBox(buf, stbl.bodyStart, stbl.end, 'stts')
  const stsc = findBox(buf, stbl.bodyStart, stbl.end, 'stsc')
  const stco = findBox(buf, stbl.bodyStart, stbl.end, 'stco')
  const co64 = findBox(buf, stbl.bodyStart, stbl.end, 'co64')
  const stss = findBox(buf, stbl.bodyStart, stbl.end, 'stss')
  const ctts = findBox(buf, stbl.bodyStart, stbl.end, 'ctts')
  const senc = findBox(buf, stbl.bodyStart, stbl.end, 'senc')
  if (!stsz || !stts || !stsc || (!stco && !co64)) return null

  const defaultSize = readU32(buf, stsz.bodyStart + 4)
  const sampleCount = readU32(buf, stsz.bodyStart + 8)
  const sizes = new Uint32Array(sampleCount)
  if (defaultSize > 0) {
    sizes.fill(defaultSize)
  } else {
    for (let i = 0; i < sampleCount; i++) {
      sizes[i] = readU32(buf, stsz.bodyStart + 12 + i * 4)
    }
  }

  // Chunk offsets
  const chunkOffsets: number[] = []
  if (stco) {
    const cnt = readU32(buf, stco.bodyStart + 4)
    for (let i = 0; i < cnt; i++) chunkOffsets.push(readU32(buf, stco.bodyStart + 8 + i * 4))
  } else if (co64) {
    const cnt = readU32(buf, co64.bodyStart + 4)
    for (let i = 0; i < cnt; i++) chunkOffsets.push(readU64(buf, co64.bodyStart + 8 + i * 8))
  }

  // Sample offsets via stsc
  const offsets = new Float64Array(sampleCount)
  const stscCount = readU32(buf, stsc.bodyStart + 4)
  let sampleIdx = 0
  for (let i = 0; i < stscCount && sampleIdx < sampleCount; i++) {
    const firstChunk = readU32(buf, stsc.bodyStart + 8 + i * 12) - 1
    const samplesPerChunk = readU32(buf, stsc.bodyStart + 8 + i * 12 + 4)
    const nextFirstChunk =
      i + 1 < stscCount ? readU32(buf, stsc.bodyStart + 8 + (i + 1) * 12) - 1 : chunkOffsets.length
    for (let ch = firstChunk; ch < nextFirstChunk && ch < chunkOffsets.length && sampleIdx < sampleCount; ch++) {
      let off = chunkOffsets[ch]
      for (let k = 0; k < samplesPerChunk && sampleIdx < sampleCount; k++) {
        offsets[sampleIdx] = off
        off += sizes[sampleIdx]
        sampleIdx++
      }
    }
  }

  // Durations & DTS via stts
  const durations = new Uint32Array(sampleCount)
  const dtsArr = new Float64Array(sampleCount)
  const sttsCount = readU32(buf, stts.bodyStart + 4)
  let sIdx = 0
  let curDts = 0
  for (let i = 0; i < sttsCount && sIdx < sampleCount; i++) {
    const cnt = readU32(buf, stts.bodyStart + 8 + i * 8)
    const delta = readU32(buf, stts.bodyStart + 8 + i * 8 + 4)
    for (let k = 0; k < cnt && sIdx < sampleCount; k++) {
      dtsArr[sIdx] = curDts
      durations[sIdx] = delta
      curDts += delta
      sIdx++
    }
  }

  // Composition offsets via ctts
  const ctsArr = new Int32Array(sampleCount)
  if (ctts) {
    const cttsVer = buf[ctts.bodyStart]
    const cttsCount = readU32(buf, ctts.bodyStart + 4)
    let cIdx = 0
    for (let i = 0; i < cttsCount && cIdx < sampleCount; i++) {
      const cnt = readU32(buf, ctts.bodyStart + 8 + i * 8)
      const offVal =
        cttsVer === 1
          ? readI32(buf, ctts.bodyStart + 8 + i * 8 + 4)
          : readU32(buf, ctts.bodyStart + 8 + i * 8 + 4)
      for (let k = 0; k < cnt && cIdx < sampleCount; k++) {
        ctsArr[cIdx++] = offVal
      }
    }
  }

  // Sync samples via stss
  const syncSet = new Uint8Array(sampleCount)
  if (stss) {
    const cnt = readU32(buf, stss.bodyStart + 4)
    for (let i = 0; i < cnt; i++) {
      const idx = readU32(buf, stss.bodyStart + 8 + i * 4) - 1
      if (idx >= 0 && idx < sampleCount) syncSet[idx] = 1
    }
  } else {
    syncSet.fill(1)
  }

  // Encryption IVs & optional subsamples via senc
  const ivs: (Uint8Array | undefined)[] = new Array(sampleCount)
  const subsamplesList: (SubsampleRange[] | undefined)[] = new Array(sampleCount)
  if (encrypted && senc) {
    const sencFlags = readU32(buf, senc.bodyStart) & 0xffffff
    const hasSubsamples = (sencFlags & 0x02) !== 0
    const sencCount = readU32(buf, senc.bodyStart + 4)
    let pos = senc.bodyStart + 8
    for (let i = 0; i < sencCount && i < sampleCount && pos + ivSize <= senc.end; i++) {
      ivs[i] = buf.slice(pos, pos + ivSize)
      pos += ivSize
      if (hasSubsamples && pos + 2 <= senc.end) {
        const subCount = readU16(buf, pos)
        pos += 2
        const subs: SubsampleRange[] = []
        for (let j = 0; j < subCount && pos + 6 <= senc.end; j++) {
          const clear = readU16(buf, pos)
          const enc = readU32(buf, pos + 2)
          pos += 6
          subs.push({ clear, encrypted: enc })
        }
        subsamplesList[i] = subs
      }
    }
  }

  const samples: Mp4Sample[] = new Array(sampleCount)
  for (let i = 0; i < sampleCount; i++) {
    samples[i] = {
      index: i,
      offset: offsets[i],
      size: sizes[i],
      dts: dtsArr[i],
      ctsOffset: ctsArr[i],
      duration: durations[i],
      isSync: syncSet[i] === 1,
      iv: ivs[i],
      subsamples: subsamplesList[i],
    }
  }

  return {
    id: trackId,
    type: trackType,
    timescale,
    duration,
    mimeCodec,
    encrypted,
    ivSize,
    tkhdBox: buf.slice(tkhd.start, tkhd.end),
    mdhdBox: buf.slice(mdhd.start, mdhd.end),
    hdlrBox: buf.slice(hdlr.start, hdlr.end),
    mediaHeaderBox: buf.slice(mediaHeader.start, mediaHeader.end),
    cleanStsdBox,
    samples,
  }
}

/** Groups samples into ~2.5s keyframe-aligned GOP segments for fast Range fetching. */
function buildGopSegments(video: ParsedTrack | null, audio: ParsedTrack | null): GopSegment[] {
  if (!video || video.samples.length === 0) return []

  const keyIndices: number[] = []
  for (let i = 0; i < video.samples.length; i++) {
    if (video.samples[i].isSync || i === 0) {
      keyIndices.push(i)
    }
  }

  const targetDurSec = 2.5
  const segs: GopSegment[] = []
  let k = 0
  let audioCursor = 0
  const aSamples = audio?.samples || []
  const aScale = audio?.timescale || 1

  while (k < keyIndices.length) {
    const vStart = keyIndices[k]
    const startSec = video.samples[vStart].dts / video.timescale
    let nextK = k + 1
    while (nextK < keyIndices.length) {
      const candSec = video.samples[keyIndices[nextK]].dts / video.timescale
      if (candSec - startSec >= targetDurSec) break
      nextK++
    }
    const vEnd = nextK < keyIndices.length ? keyIndices[nextK] : video.samples.length
    const lastV = video.samples[vEnd - 1]
    const endSec = (lastV.dts + lastV.duration) / video.timescale

    const aStart = audioCursor
    if (nextK >= keyIndices.length) {
      audioCursor = aSamples.length
    } else {
      while (audioCursor < aSamples.length && aSamples[audioCursor].dts / aScale < endSec) {
        audioCursor++
      }
    }
    const aEnd = audioCursor

    let minByte = Infinity
    let maxByte = 0
    for (let i = vStart; i < vEnd; i++) {
      const s = video.samples[i]
      if (s.offset < minByte) minByte = s.offset
      if (s.offset + s.size - 1 > maxByte) maxByte = s.offset + s.size - 1
    }
    for (let i = aStart; i < aEnd; i++) {
      const s = aSamples[i]
      if (s.offset < minByte) minByte = s.offset
      if (s.offset + s.size - 1 > maxByte) maxByte = s.offset + s.size - 1
    }

    segs.push({
      index: segs.length,
      startSec,
      endSec,
      videoStart: vStart,
      videoEnd: vEnd,
      audioStart: aStart,
      audioEnd: aEnd,
      minByte: Number.isFinite(minByte) ? minByte : 0,
      maxByte,
    })
    k = nextK
  }

  return segs
}

/** Builds a clean single-track MSE Initialization Segment (ftyp + moov with mvex/trex). */
export function buildInitSegment(track: ParsedTrack): Uint8Array {
  const ftypPayload = new Uint8Array([
    0x69, 0x73, 0x6f, 0x35, // major brand: iso5
    0x00, 0x00, 0x00, 0x01, // minor version
    0x69, 0x73, 0x6f, 0x6d, // isom
    0x69, 0x73, 0x6f, 0x35, // iso5
    0x64, 0x61, 0x73, 0x68, // dash
    0x6d, 0x70, 0x34, 0x31, // mp41
  ])
  const ftyp = makeBox('ftyp', ftypPayload)

  // mvhd v0 with duration=0 (MSE uses MediaSource.duration + fragment durations)
  const mvhdBody = new Uint8Array(96)
  writeU32(mvhdBody, 8, track.timescale) // timescale
  writeU32(mvhdBody, 12, 0) // duration = 0 for fragmented
  writeU32(mvhdBody, 16, 0x00010000) // rate 1.0
  mvhdBody[20] = 0x01 // volume 1.0
  // identity matrix at offset 32..68
  writeU32(mvhdBody, 32, 0x00010000)
  writeU32(mvhdBody, 48, 0x00010000)
  writeU32(mvhdBody, 64, 0x40000000)
  writeU32(mvhdBody, 92, track.id + 1) // next_track_ID
  const mvhd = makeFullBox('mvhd', 0, 0, mvhdBody)

  // Patch tkhd duration to 0 so fragmented timing is clean
  const tkhd = track.tkhdBox.slice()
  const tkhdVer = tkhd[8]
  if (tkhdVer === 0) writeU32(tkhd, 8 + 20, 0)
  else writeU64(tkhd, 8 + 28, 0)

  // Patch mdhd duration to 0
  const mdhd = track.mdhdBox.slice()
  const mdhdVer = mdhd[8]
  if (mdhdVer === 0) writeU32(mdhd, 8 + 16, 0)
  else writeU64(mdhd, 8 + 24, 0)

  // Minimal dinf + empty stbl tables
  const urlBox = makeFullBox('url ', 0, 1)
  const drefCnt = new Uint8Array(4)
  writeU32(drefCnt, 0, 1)
  const dinf = makeBox('dinf', makeFullBox('dref', 0, 0, drefCnt, urlBox))

  const zero4 = new Uint8Array(4)
  const zero8 = new Uint8Array(8)
  const stbl = makeBox(
    'stbl',
    track.cleanStsdBox,
    makeFullBox('stts', 0, 0, zero4),
    makeFullBox('stsc', 0, 0, zero4),
    makeFullBox('stsz', 0, 0, zero8),
    makeFullBox('stco', 0, 0, zero4),
  )

  const minf = makeBox('minf', track.mediaHeaderBox, dinf, stbl)
  const mdia = makeBox('mdia', mdhd, track.hdlrBox, minf)
  const trak = makeBox('trak', tkhd, mdia)

  // mvex -> trex
  const trexBody = new Uint8Array(20)
  writeU32(trexBody, 0, track.id)
  writeU32(trexBody, 4, 1) // default_sample_description_index
  const mvex = makeBox('mvex', makeFullBox('trex', 0, 0, trexBody))

  const moov = makeBox('moov', mvhd, trak, mvex)
  return concatBytes([ftyp, moov])
}

/** Builds a clear MSE Media Segment (moof + mdat) for one track's decrypted samples. */
export function buildMediaSegment(
  trackId: number,
  sequenceNumber: number,
  samples: Mp4Sample[],
  payloads: Uint8Array[],
): Uint8Array {
  const count = samples.length
  const baseDecodeTime = count > 0 ? samples[0].dts : 0

  const mfhdBody = new Uint8Array(4)
  writeU32(mfhdBody, 0, sequenceNumber)
  const mfhd = makeFullBox('mfhd', 0, 0, mfhdBody)

  // tfhd: flags 0x020000 (default-base-is-moof)
  const tfhdBody = new Uint8Array(4)
  writeU32(tfhdBody, 0, trackId)
  const tfhd = makeFullBox('tfhd', 0, 0x020000, tfhdBody)

  // tfdt v1 (64-bit baseMediaDecodeTime)
  const tfdtBody = new Uint8Array(8)
  writeU64(tfdtBody, 0, baseDecodeTime)
  const tfdt = makeFullBox('tfdt', 1, 0, tfdtBody)

  // trun v1: data_offset(0x01) + duration(0x100) + size(0x200) + flags(0x400) + cts(0x800) = 0x000F01
  const trunBody = new Uint8Array(8 + count * 16)
  writeU32(trunBody, 0, count)
  // data_offset at offset 4 will be patched once moof size is known
  for (let i = 0; i < count; i++) {
    const s = samples[i]
    const off = 8 + i * 16
    writeU32(trunBody, off, s.duration)
    writeU32(trunBody, off + 4, payloads[i].byteLength)
    // Sample flags: sync frame = 0x02000000, non-sync = 0x01010000
    writeU32(trunBody, off + 8, s.isSync ? 0x02000000 : 0x01010000)
    writeI32(trunBody, off + 12, s.ctsOffset)
  }
  const trun = makeFullBox('trun', 1, 0x000f01, trunBody)

  const traf = makeBox('traf', tfhd, tfdt, trun)
  const moof = makeBox('moof', mfhd, traf)

  // Patch trun data_offset inside moof: points to mdat payload (moof.byteLength + 8)
  const trunDataOffsetPos = moof.byteLength - trun.byteLength + 16
  writeI32(moof, trunDataOffsetPos, moof.byteLength + 8)

  const mdat = makeBox('mdat', ...payloads)
  return concatBytes([moof, mdat])
}

const ENCRYPTION_BOX_TYPES = new Set(['senc', 'saiz', 'saio', 'pssh', 'schm', 'schi', 'sinf'])

/**
 * Rebuilds a clean stsd box from a raw stsd box inside moov:
 * - renames encv/enca -> original frma (and normalizes hev1 -> hvc1 for iOS AVFoundation)
 * - strips sinf boxes completely
 */
function rebuildCleanStsd(buf: Uint8Array, stsd: BoxView): Uint8Array {
  const entryCount = readU32(buf, stsd.bodyStart + 4)
  let pos = stsd.bodyStart + 8
  const entries: Uint8Array[] = []

  for (let i = 0; i < entryCount && pos + 8 <= stsd.end; i++) {
    const entrySize = readU32(buf, pos)
    if (entrySize < 8 || pos + entrySize > stsd.end) break
    const entryEnd = pos + entrySize
    const entryType = readType(buf, pos + 4)

    const isVideo =
      entryType === 'encv' ||
      entryType === 'avc1' ||
      entryType === 'avc3' ||
      entryType === 'hvc1' ||
      entryType === 'hev1' ||
      entryType === 'mp4v'
    const isAudio = entryType === 'enca' || entryType === 'mp4a'

    if (!isVideo && !isAudio) {
      entries.push(buf.slice(pos, entryEnd))
      pos = entryEnd
      continue
    }

    const fixedHeaderLen = isVideo ? 86 : 36
    const childStart = pos + fixedHeaderLen
    if (childStart > entryEnd) {
      entries.push(buf.slice(pos, entryEnd))
      pos = entryEnd
      continue
    }

    let origFormat = entryType
    const cleanChildren: Uint8Array[] = []
    for (const child of iterBoxes(buf, childStart, entryEnd)) {
      if (child.type === 'sinf') {
        const frma = findBox(buf, child.bodyStart, child.end, 'frma')
        if (frma && frma.end - frma.bodyStart >= 4) {
          origFormat = readType(buf, frma.bodyStart)
        }
        continue
      }
      cleanChildren.push(buf.slice(child.start, child.end))
    }

    if (origFormat === 'hev1') origFormat = 'hvc1'
    const entryFixed = buf.slice(pos + 8, childStart)
    entries.push(makeBox(origFormat, entryFixed, ...cleanChildren))
    pos = entryEnd
  }

  const countBuf = new Uint8Array(4)
  writeU32(countBuf, 0, entries.length)
  return makeFullBox('stsd', 0, 0, countBuf, ...entries)
}

function stripEncryptionFromContainer(buf: Uint8Array, box: BoxView): Uint8Array {
  const children: Uint8Array[] = []
  for (const child of iterBoxes(buf, box.bodyStart, box.end)) {
    if (ENCRYPTION_BOX_TYPES.has(child.type)) {
      continue
    }
    if (child.type === 'stsd') {
      children.push(rebuildCleanStsd(buf, child))
    } else if (
      child.type === 'trak' ||
      child.type === 'mdia' ||
      child.type === 'minf' ||
      child.type === 'stbl'
    ) {
      children.push(stripEncryptionFromContainer(buf, child))
    } else {
      children.push(buf.slice(child.start, child.end))
    }
  }
  return makeBox(box.type, ...children)
}

/**
 * Strips all CENC encryption metadata (sinf/senc/saiz/saio/pssh) from an entire MP4 buffer
 * while keeping exact mdat/chunk offsets intact via a top-level `free` padding box.
 * Used as a universal zero-server-bandwidth native <video src="blob:..."> fallback (e.g. iOS Safari).
 */
export function stripCencFromMp4(mp4: Uint8Array, moovStart: number, moovSize: number): Uint8Array {
  const moovView: BoxView = {
    type: 'moov',
    start: moovStart,
    headerSize: 8,
    size: moovSize,
    bodyStart: moovStart + 8,
    end: moovStart + moovSize,
  }
  const cleanMoov = stripEncryptionFromContainer(mp4, moovView)

  // If moov is at the end of the file (after mdat), we can simply replace the tail.
  if (moovStart + moovSize === mp4.byteLength) {
    const out = new Uint8Array(moovStart + cleanMoov.byteLength)
    out.set(mp4.subarray(0, moovStart), 0)
    out.set(cleanMoov, moovStart)
    return out
  }

  const diff = moovSize - cleanMoov.byteLength
  if (diff === 0) {
    mp4.set(cleanMoov, moovStart)
    return mp4
  }
  if (diff >= 8) {
    // Write cleanMoov + standard top-level `free` padding so all mdat/stco/co64 offsets remain 100% untouched.
    mp4.set(cleanMoov, moovStart)
    const padStart = moovStart + cleanMoov.byteLength
    writeU32(mp4, padStart, diff)
    mp4[padStart + 4] = 0x66 // 'f'
    mp4[padStart + 5] = 0x72 // 'r'
    mp4[padStart + 6] = 0x65 // 'e'
    mp4[padStart + 7] = 0x65 // 'e'
    mp4.fill(0, padStart + 8, moovStart + moovSize)
    return mp4
  }

  // Rare case: diff is 1..7 or negative (unencrypted MP4 without sinf/senc); original offsets already valid if unchanged.
  return mp4
}
