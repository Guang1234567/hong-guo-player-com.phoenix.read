// vff 直喂引擎适配器（整集落盘静态文件，全局轴 <video>.src）。
//
// 后端整集 remux 落盘为完整 fMP4 静态文件，按字节 Range 分发；元素本地 currentTime 即全局
// 秒，无需 offset 补偿。续播位置由 metadata 就绪后拨 currentTime 表达；事件桥 / 播放控制
// 复用 BaseContext。

import type { BaseContext } from '../../playerSession'
import type { EngineAdapter } from '../../playerSource'
import { toMediaUrl } from '@/api/client'

/** 创建 vff 直喂引擎适配器。 */
export function createVffEngine(ctx: BaseContext): EngineAdapter {
  const video = ctx.video
  const url = ctx.stream.vff_url ?? ''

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
    if (!url) throw new Error('vff: no url available')
    startSec = startSeconds
    video.preload = 'auto'
    video.addEventListener('loadedmetadata', onLoadedMetadataOnce)
    // 落盘静态文件整集从头，续播位置由元素 currentTime 表达。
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
    mode: 'vff',
    isBlobMode: false,
    start,
    seekTo,
    cleanup,
  }
}
