import { ref, watch, onMounted, onBeforeUnmount, nextTick, type Ref } from 'vue'

/**
 * 对齐 MyDouyin `autoPager`（internal/app/autoload.go）的无限滚动状态机。
 *
 * 原实现是自绘 List 每帧重判 footer 距窗口距离；浏览器原生滚动下用双通道复刻：
 *  1. IntersectionObserver 边沿回调（哨兵进入 / 离开视口）；
 *  2. 数据落地、守卫状态变化后 `nextTick` 复检哨兵是否仍在预加载边距内。
 * 这样加载完下一页、哨兵仍留在视口内时能继续续拉，不必等用户再滚一次。
 */
export interface InfiniteScrollOptions {
  /** 哨兵元素 ref（模板里的 .list-sentinel） */
  sentinel: Ref<HTMLElement | null>
  /** 当前列表条数（对应 autoPager.rows） */
  count: Ref<number>
  /** 是否允许现在加载：hasMore && !loadingMore && !loading && count > 0 */
  can: () => boolean
  /** 拉取下一页（可返回 Promise，便于等待落地后判定是否有新增） */
  onLoadMore: () => void | Promise<void>
  /** 距窗口多少 px 内视为可加载，默认 160（autoLoadMargin） */
  margin?: number
  /** 在视口内停留多久才加载，默认 300ms（autoLoadDwell） */
  dwell?: number
  /** 哨兵一直没离开视口最多连灌页数，默认 5（autoLoadFills） */
  fills?: number
  /** 连续无新增页数封顶，默认 2（autoLoadStalls） */
  stalls?: number
}

function inViewMargin(el: HTMLElement, margin: number): boolean {
  const r = el.getBoundingClientRect()
  const vh = window.innerHeight || document.documentElement.clientHeight
  return r.bottom >= -margin && r.top <= vh + margin
}

export function useInfiniteScroll(opts: InfiniteScrollOptions) {
  const { sentinel, count, can, onLoadMore } = opts
  const margin = opts.margin ?? 160
  const dwell = opts.dwell ?? 300
  const fillsCap = opts.fills ?? 5
  const stallsCap = opts.stalls ?? 2

  // 对齐 autoPager 字段：rows / since / stalls / fills
  let rows = 0
  let since = 0 // 进入视口时间戳，0 表示不在
  let stalls = 0
  let fills = 0

  // 显示层 spinner：与页面并发锁 loadingMore 解耦。兜底探测（连续无新增）期间
  // 转圈保持不断，只有本轮有新增或已判耗尽才收起，避免中途消失又重出。
  const spinVisible = ref(false)
  let inFlight = false

  let observer: IntersectionObserver | null = null
  let dwellTimer: ReturnType<typeof setTimeout> | null = null

  function clearDwellTimer() {
    if (dwellTimer !== null) {
      clearTimeout(dwellTimer)
      dwellTimer = null
    }
  }

  async function runMore() {
    const start = count.value
    inFlight = true
    // 非兜底探测轮（上一轮有新增）才抬转圈；探测轮保持常显不断。
    if (stalls === 0) spinVisible.value = true
    try {
      await Promise.resolve(onLoadMore())
    } finally {
      await nextTick()
      inFlight = false
      const empty = count.value <= start
      // 连续无新增计数在落地后直接判定：有新增清零，无新增累加；不依赖下一次重判。
      if (empty) stalls++
      else stalls = 0
      // 有新增或已判耗尽才收起；探测中途保持显，交给收尾文案。
      if (!empty || !can()) spinVisible.value = false
      // fresh=0 时条数不变，watch(count) 不会触发，落地后主动复检一次，避免干等 watch(can)。
      nextTick(evaluate)
    }
  }

  function evaluate() {
    const el = sentinel.value
    if (!el) return
    const n = count.value
    const inNow = inViewMargin(el, margin)

    // rows 变化：列表重新开始（变少）时 fills 清零；整体重置 stalls/since。
    if (n !== rows) {
      if (n < rows) fills = 0
      rows = n
      stalls = 0
      since = 0
      spinVisible.value = false
    }
    if (!inNow) fills = 0

    // 上一次请求还在飞，不重入；停在飞期间 spinner 由 runMore 兜底管。
    if (inFlight) return

    if (!inNow || !can() || rows === 0 || fills >= fillsCap || stalls >= stallsCap) {
      since = 0
      // 不再继续拉、且没有请求在飞：兜底收起 spinner，避免封顶/离视口后常显挂死。
      spinVisible.value = false
      return
    }

    if (dwell > 0) {
      const now = Date.now()
      if (since === 0) since = now
      const wait = dwell - (now - since)
      if (wait > 0) {
        clearDwellTimer()
        dwellTimer = setTimeout(() => {
          dwellTimer = null
          evaluate()
        }, wait)
        return
      }
    }
    since = 0

    fills++
    void runMore()
  }

  function ensureObserver() {
    if (!sentinel.value) return
    observer?.disconnect()
    observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((en) => en.isIntersecting)) evaluate()
      },
      { root: null, rootMargin: `${margin}px 0px`, threshold: 0 },
    )
    observer.observe(sentinel.value)
  }

  // 数据落地、守卫状态变化后复检（对齐 MyDouyin 每次重渲染重判 footer）。
  watch(count, () => nextTick(evaluate))
  watch(() => can(), () => nextTick(evaluate))

  watch(sentinel, ensureObserver)
  onMounted(ensureObserver)

  onBeforeUnmount(() => {
    observer?.disconnect()
    observer = null
    clearDwellTimer()
  })

  return { evaluate, spinVisible }
}
