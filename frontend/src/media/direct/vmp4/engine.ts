// vmp4 直喂引擎适配器（全局轴 <video>.src）。
//
// vmp4 纯 Go 路线保留整集原始 pts，元素本地 currentTime 即全局秒，无需 offset 补偿；
// 续播位置由 metadata 就绪后拨 currentTime 表达。事件桥 / 播放控制复用 BaseContext。

import type { BaseContext } from '../../playerSession'
import type { EngineAdapter } from '../../playerSource'
import { toMediaUrl } from '@/api/client'

/** 创建 vmp4 直喂引擎适配器。 */
export function createVmp4Engine(ctx: BaseContext): EngineAdapter {
  const video = ctx.video
  const url = ctx.stream.vmp4_url ?? ''

  // 续播秒：metadata 就绪后把播放头拨到该全局位置（全局轴口径）。
  let startSec = 0

  function onLoadedMetadataOnce(): void {
    if (startSec > 0 && Number.isFinite(video.duration)) {
      try {
        video.currentTime = startSec
      } catch {
        /* ignore */
      }
    }
  }

  async function start(startSeconds = 0): Promise<void> {
    if (!url) throw new Error('vmp4: no url available')
    startSec = startSeconds
    video.preload = 'auto'
    video.addEventListener('loadedmetadata', onLoadedMetadataOnce)
    // vmp4 保留全局 pts，忽略 ?start= query，位置由元素 currentTime 表达。
    video.src = toMediaUrl(url)
    video.load()
    ctx.bridgeVideoEvents()
  }

  function seekTo(sec: number): void {
    ctx.seekTo(sec)
  }

  function cleanup(): void {
    video.removeEventListener('loadedmetadata', onLoadedMetadataOnce)
    try {
      video.removeAttribute('src')
    } catch {
      /* ignore */
    }
    video.load()
  }

  return {
    mode: 'vmp4',
    isBlobMode: false,
    start,
    seekTo,
    cleanup,
  }
}
