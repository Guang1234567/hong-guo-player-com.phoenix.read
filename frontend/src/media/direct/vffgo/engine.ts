// vffgo 直喂引擎适配器（无状态主 mux，<video>.src 直喂）。
//
// 与 vmp4/vff 直喂同构：媒体地址取 stream.vffgo_url（后端无状态主 mux 路径），
// 不建会话、不调后端释放接口；后端不持有每会话 listener 句柄。
// 上游凭证不透传前端，事件桥 / 播放控制复用 BaseContext。

import type { BaseContext } from '../../playerSession'
import type { EngineAdapter } from '../../playerSource'
import { toMediaUrl } from '@/api/client'

/** 创建 vffgo 直喂引擎适配器。 */
export function createVffgoEngine(ctx: BaseContext): EngineAdapter {
  const video = ctx.video
  const url = ctx.stream.vffgo_url ?? ''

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
    if (!url) throw new Error('vffgo: no url available')
    startSec = startSeconds
    video.preload = 'auto'
    video.addEventListener('loadedmetadata', onLoadedMetadataOnce)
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
    mode: 'vffgo',
    isBlobMode: false,
    start,
    seekTo,
    cleanup,
  }
}
