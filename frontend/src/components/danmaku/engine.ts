/**
 * 弹幕调度算法（纯 TS，不依赖 Vue / DOM）。
 *
 * 从 DanmakuLayer.vue 抽出：轨道避让、归并折叠与时间窗、轨道选择、
 * 释放悬停就近换轨、宽度 / 时长估算、徽章档位。组件只负责挂载状态、
 * 读取 DOM 几何与绑定事件。
 *
 * 口径对齐参照仓 MyDouyin（internal/app/danmaku.go）。
 */
import { splitSpans, spanWidthEm, type DmSpan } from './emoji'
import { foldKey } from './folding'

// ---- 常量（对齐参照端）----
export const TRACK_COUNT = 7
export const TOP_OFFSET = 14
export const LANE_HEIGHT = 30
export const FONT_SIZE = 18
export const DM_GAP = 24 // 同轨两条弹幕之间保留的 px 间距

const STALE_MS = 1500 // 超过此时长未入场的迟到弹幕丢弃
const SPAWN_CAP = 4 // 单次调度最多新入场条数
const SEEK_JUMP_MS = 2500 // 播放头跳变超过此时长视为 seek，重建光标

export interface LaneTail {
  startAt: number
  widthPx: number
  duration: number
  /** 该轨尾部弹幕所属的折叠组首；无组首时为 null。 */
  group: ActiveItem | null
}

/** 组首后方紧邻弹幕的几何快照（对齐参照端 laneTail behind）。 */
export interface TailSnapshot {
  startAt: number
  widthPx: number
  duration: number
}

export interface ActiveItem {
  key: string
  spans: DmSpan[]
  fold: string
  count: number
  track: number
  duration: number
  widthPx: number
  /** 入场时刻的真实时钟（performance.now，避让轨迹快照用）。 */
  bornAt: number
  /** 入场时刻的视频时间轴（ms，归并时间窗基准；对齐参照端 b.At）。 */
  bornAtMs: number
  /** 后方紧邻弹幕快照；组首挂角标加宽前据此做反向避让。 */
  behind: TailSnapshot | null
  /** 累计被按住静止的真实时钟时长（ms；对齐参照端 dmHeld.by）。 */
  heldBy: number
  /** 本次按住起始的真实时钟时刻（对齐参照端 dmHeld.since）。 */
  heldSince: number
  /** 当前是否被按住静止（对齐参照端 dmHeld.still）。 */
  heldStill: boolean
}

/** 喂入引擎的弹幕最小结构（与 api/client.ts 的 Danmaku 兼容）。 */
export interface DanmakuLike {
  id?: string
  text: string
  offset_ms: number
}

/** 估算一条弹幕（含归并角标）的显示宽度，单位 px。 */
export function estimateWidth(spans: DmSpan[], count: number): number {
  let em = spanWidthEm(spans)
  if (count >= 2) {
    // ×(0.62em) + 数字每位 0.5em（0.84em 粗体）+ 胶囊左右内边距 + 间距
    const digits = String(count).length
    em += 0.55 + 0.5 * digits + 0.63 + 0.28
  }
  return em * FONT_SIZE
}

/** 一条弹幕的飞行时长（秒），随字数在 6.5~10s 间收敛。 */
export function durationFor(em: number): number {
  return Math.max(6.5, Math.min(10, 7 + em * 0.06))
}

/**
 * 宽度感知的同轨避让（对齐参照端 keepsClear）：
 * 新弹幕在 at 时刻、宽 tw、速度 v 出发，判断该轨道上一条尾部是否已让出足够间距，
 * 且新弹幕不会在旧弹幕离场前追上它。
 */
export function keepsClear(
  tail: LaneTail | null,
  at: number,
  tw: number,
  v: number,
  W: number,
): boolean {
  if (!tail) return true
  // at / startAt 为 performance.now() 毫秒，duration 为秒，这里统一换算成秒。
  const dtSec = (at - tail.startAt) / 1000
  if (dtSec < 0) return false
  const v0 = (W + tail.widthPx) / tail.duration
  // 旧弹幕尾部让出 dmGap 间距
  if (v0 * dtSec < tail.widthPx + DM_GAP) return false
  // 新弹幕更快：旧弹幕头部离场前不能被追上
  if (v > v0) {
    const headRemaining = tail.duration - dtSec
    if (headRemaining > 0 && headRemaining * v > W - DM_GAP) return false
  }
  return true
}

/** 归并角标档位：≥50 红、≥10 橙、其余金。 */
export function badgeClass(count: number): 'dm-badge-hot' | 'dm-badge-warm' | 'dm-badge-cool' {
  if (count >= 50) return 'dm-badge-hot'
  if (count >= 10) return 'dm-badge-warm'
  return 'dm-badge-cool'
}

export interface FeedInput {
  items: DanmakuLike[]
  nowMs: number
  playing: boolean
  screenW: number
  perfNow: number
}

/**
 * 弹幕调度引擎：持有在飞列表、各轨尾部记录与入场光标。
 * 不读取 DOM；换轨避让用速度轨迹模型（双向 keepsClear）判定。
 */
export class DanmakuEngine {
  active: ActiveItem[] = []
  laneTail: (LaneTail | null)[] = new Array<LaneTail | null>(TRACK_COUNT).fill(null)
  hoverKey: string | null = null
  nextIdx = 0
  lastTimeMs = -1
  screenW = 1280

  /** seek / 切集 / 关闭重开：清空在飞弹幕并把光标定位到当前时刻之后。 */
  resetCursor(timeMs: number, items: DanmakuLike[]): void {
    this.active.splice(0, this.active.length)
    this.laneTail.fill(null)
    this.hoverKey = null
    this.nextIdx = items.findIndex((d) => d.offset_ms >= timeMs)
    if (this.nextIdx < 0) this.nextIdx = items.length
  }

  /** 在飞列表中按归一化文本找可折入的组首（受归并时间窗约束）。 */
  private findMerge(key: string, nowMs: number, W: number): ActiveItem | null {
    // 同一 fold 可能并存老超窗组首与新组首（老条目动画结束前仍在 active）：
    // 对齐参照端 repeat[key] 只认当前组首，故逐条跳过超窗残留，命中首个窗内组首。
    for (const it of this.active) {
      if (it.fold !== key) continue
      // 对齐参照端 g.until：只在组首头部飞到屏幕中点之前折入；过窗另起一条。
      // 年龄按视频时间轴算（对齐 b.At），暂停 / seek / 倍速不会让真实时钟虚走超窗。
      const halfRatio = W / 2 / (W + it.widthPx)
      const ageSec = (nowMs - it.bornAtMs) / 1000
      if (ageSec <= it.duration * halfRatio) return it
    }
    return null
  }

  /**
   * 并入前反向避让（对齐参照端 dmFold）：组首挂角标加宽后，尾部是否仍让出
   * dmGap 给后方紧邻弹幕，且后车不会追上组首；不通过则放弃并入、另起新轨。
   */
  private fitsBehind(head: ActiveItem, W: number): boolean {
    const behind = head.behind
    if (!behind) return true
    const room = estimateWidth(head.spans, head.count + 1)
    if (room <= head.widthPx) return true
    // 前车（组首，按 room 加宽）快照；后车速度按其自身几何估算。
    const headAfter: LaneTail = { startAt: this.effectiveStart(head), widthPx: room, duration: head.duration, group: null }
    const behindV = (W + behind.widthPx) / behind.duration
    return keepsClear(headAfter, behind.startAt, behind.widthPx, behindV, W)
  }

  /**
   * 自上而下选第一条可安全进入的轨道；全部轨道都避让不开时返回 -1，
   * 对齐参照端 lane=-1：超载弹幕丢弃，不再兜底强塞进最空轨。
   */
  private chooseTrack(tw: number, v: number, now: number, W: number): number {
    for (let t = 0; t < TRACK_COUNT; t++) {
      if (keepsClear(this.laneTail[t], now, tw, v, W)) return t
    }
    return -1
  }

  /** 按当前播放时刻调度一批弹幕入场 / 归并。 */
  feed({ items, nowMs, playing, screenW: W, perfNow }: FeedInput): void {
    this.screenW = W
    if (this.lastTimeMs < 0 || Math.abs(nowMs - this.lastTimeMs) > SEEK_JUMP_MS) {
      this.resetCursor(nowMs, items)
    }
    this.lastTimeMs = nowMs
    if (!playing) return

    let spawned = 0
    while (this.nextIdx < items.length && items[this.nextIdx].offset_ms <= nowMs) {
      const dm = items[this.nextIdx]
      this.nextIdx++
      if (nowMs - dm.offset_ms > STALE_MS || spawned >= SPAWN_CAP) continue

      const spans = splitSpans(dm.text)
      const key = foldKey(dm.text)

      const merged = this.findMerge(key, nowMs, W)
      if (merged && this.fitsBehind(merged, W)) {
        merged.count++
        merged.widthPx = estimateWidth(merged.spans, merged.count)
        continue
      }

      const widthPx = estimateWidth(spans, 1)
      const em = spanWidthEm(spans)
      const duration = durationFor(em)
      const v = (W + widthPx) / duration
      const chosen = this.chooseTrack(widthPx, v, perfNow, W)
      // 全满：超载弹幕丢弃，对齐参照端 lane=-1，不挂尾、不入场。
      if (chosen < 0) continue
      const old = this.laneTail[chosen]
      const item: ActiveItem = {
        key: `${dm.id || this.nextIdx}-${perfNow}-${chosen}`,
        spans,
        fold: key,
        count: 1,
        track: chosen,
        duration,
        widthPx,
        bornAt: perfNow,
        bornAtMs: nowMs,
        behind: null,
        heldBy: 0,
        heldSince: 0,
        heldStill: false,
      }
      // 旧尾部若属于折叠组首，把新车记为该组首后方紧邻弹幕（对齐参照端 g.behind=t，
      // 存的是后方新车的几何：入场时刻/宽/时长），供并入前反向避让。
      if (old?.group) {
        old.group.behind = { startAt: perfNow, widthPx, duration }
      }
      this.laneTail[chosen] = { startAt: perfNow, widthPx, duration, group: item }
      this.active.push(item)
      spawned++
    }
  }

  /** 动画结束后移除一条在飞弹幕。 */
  remove(key: string): void {
    if (this.hoverKey === key) this.hoverKey = null
    this.active = this.active.filter((item) => item.key !== key)
  }

  /** 一条弹幕的飞行速度 px/s。 */
  private speedOf(it: ActiveItem): number {
    return (this.screenW + it.widthPx) / it.duration
  }

  /** 等效起飞时刻：入场时刻 + 累计被按住静止的时长（对齐参照端 bulletStart + dmHeld.by）。 */
  private effectiveStart(it: ActiveItem): number {
    return it.bornAt + it.heldBy
  }

  /** 还原成车道尾部记录：起飞时刻取折算后的等效起飞时刻。 */
  private tailOf(it: ActiveItem): LaneTail {
    return { startAt: this.effectiveStart(it), widthPx: it.widthPx, duration: it.duration, group: null }
  }

  /**
   * 双向轨迹避让（对齐参照端 fliesClear）：a、b 同轨时，互判谁在后方都不会在
   * 前车离场前追上。不用瞬时像素矩形——那样预判不了恢复滚动后两车靠近重叠。
   */
  private trajectoryClear(a: ActiveItem, b: ActiveItem, now: number): boolean {
    return (
      keepsClear(this.tailOf(b), now, a.widthPx, this.speedOf(a), this.screenW) &&
      keepsClear(this.tailOf(a), now, b.widthPx, this.speedOf(b), this.screenW)
    )
  }

  /**
   * 释放悬停：原轨轨迹仍与在飞弹幕相贴时，按下1、上1、下2、上2…的顺序找一条
   * 轨迹不冲突的轨道换过去；都不清则留在原轨。
   *
   * conflict 由组件基于实时 DOM 矩形给出瞬时水平间距判定（对齐参照端 fliesClear 用
   * out[i].x 判断前后），作为硬门槛；轨迹预判只用来兜“恢复滚动后会不会追上”。
   * 不传 conflict 时退回纯轨迹模型（仅用于测试 / 无 DOM 环境）。
   */
  /** 进入悬停：记录本次按住起始时刻（对齐参照端 holdUnder 置 h.still / h.since）。 */
  markHoldStart(item: ActiveItem): void {
    if (item.heldStill) return
    item.heldStill = true
    item.heldSince = performance.now()
  }

  releaseHover(
    item: ActiveItem,
    conflict?: (me: ActiveItem, other: ActiveItem) => boolean,
  ): void {
    const now = performance.now()
    // 松开：把本次按住静止的时长累计进 heldBy，退出静止态（对齐参照端 h.by += at-h.since）。
    if (item.heldStill) {
      item.heldBy += Math.max(0, now - item.heldSince)
      item.heldStill = false
    }
    const effStart = this.effectiveStart(item)
    const others = this.active.filter((i) => i.key !== item.key)
    const trackClear = (track: number) =>
      !others.some((o) => {
        if (o.track !== track) return false
        if (conflict && conflict(item, o)) return true
        return !this.trajectoryClear(item, o, now)
      })

    if (!trackClear(item.track)) {
      for (let k = 1; k <= 2 * TRACK_COUNT; k++) {
        const to = k % 2 === 1 ? item.track + (k + 1) / 2 : item.track - k / 2
        if (to >= 0 && to < TRACK_COUNT && trackClear(to)) {
          item.track = to
          break
        }
      }
    }
    // 释放后把所在轨尾部记录刷成折算后的等效起飞时刻，后续新弹幕按本条避让。
    this.laneTail[item.track] = {
      startAt: effStart,
      widthPx: item.widthPx,
      duration: item.duration,
      group: item.count >= 2 ? item : null,
    }
  }
}
