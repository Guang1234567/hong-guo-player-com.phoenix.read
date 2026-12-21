// vff 直喂引擎适配器（offset 口径 <video>.src）。
//
// vff 库内 remux 用 default_base_moof，seek 后首 moof 为基准、片内时间从近 0 重排；
// 全局位置靠 offsetSec 补偿：上报时间 = offsetSec + 元素片内 currentTime。续播目标秒随
// ?start=<秒> 带给后端做时间戳定位，元素本地播放头不再额外拨动。

import type { BaseContext } from '../../playerSession'
import type { EngineAdapter } from '../../playerSource'
import { buildSeekURL, toMediaUrl } from '@/api/client'

/** 创建 vff 直喂引擎适配器。 */
export function createVffEngine(ctx: BaseContext): EngineAdapter {
  const video = ctx.video
  const url = ctx.stream.vff_url ?? ''

  // 本次流起点全局秒（offset 基准）；片内 currentTime 从 0 起。
  let offsetSec = 0
  // 重连后一次性恢复播放的回调（挂在新流 canplay 上）；cleanup / 再次重连前解绑。
  let resumeHandler: (() => void) | null = null

  function applyOffset(sec: number): void {
    offsetSec = sec
    ctx.offsetSec = sec
  }

  function detachResume(): void {
    if (resumeHandler) {
      video.removeEventListener('canplay', resumeHandler)
      resumeHandler = null
    }
  }

  async function start(startSeconds = 0): Promise<void> {
    if (!url) throw new Error('vff: no url available')
    applyOffset(startSeconds > 0 ? startSeconds : 0)
    video.preload = 'auto'
    // 续播秒随 ?start= 带给后端，按时间戳 seek 到附近关键帧；片内本地时间不拨位。
    video.src = toMediaUrl(buildSeekURL(url, startSeconds))
    video.load()
    ctx.bridgeVideoEvents()
  }

  function seekTo(sec: number): void {
    const local = sec - offsetSec
    const dur = Number.isFinite(video.duration) ? video.duration : 0
    // 目标落在本片内可寻址范围：拨片内播放头；否则重连到目标秒起一段新流。
    if (local >= 0 && local <= dur) {
      try {
        video.currentTime = local
      } catch {
        /* ignore */
      }
      return
    }
    // 越界重连：新资源经 load() 默认暂停，浏览器不会再派发 pause 事件。这里先记下重连前的
    // 播放意图，新流 canplay 后按该意图恢复；若此前在暂停则保持暂停，不自动起播。
    const wasPlaying = !video.paused
    applyOffset(sec)
    detachResume()
    video.src = toMediaUrl(buildSeekURL(url, sec))
    video.load()
    resumeHandler = () => {
      detachResume()
      if (ctx.destroyed) return
      if (wasPlaying) {
        // 起播成功后浏览器派发 playing，底座状态推回播放；被拦截则回退到暂停态。
        video.play().catch(() => ctx.emitStatus('paused'))
      }
    }
    video.addEventListener('canplay', resumeHandler)
  }

  function cleanup(): void {
    detachResume()
    ctx.offsetSec = 0
    try {
      video.removeAttribute('src')
    } catch {
      /* ignore */
    }
    video.load()
  }

  return {
    mode: 'vff',
    isBlobMode: false,
    start,
    seekTo,
    cleanup,
  }
}
