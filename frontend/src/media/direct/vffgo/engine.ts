// vffgo 直喂引擎适配器（独立随机端口子 mux，<video>.src 直喂）。
//
// 与 vmp4/vff 直喂同构：钥匙取 stream 上的 token；start 时经 Wails RPC binding
// OpenSession(token) 由后端按主表 entry 快照起独立 listener，返回
// http://127.0.0.1:<random_port>/<token> 绝对地址；cleanup 调 CloseSession 释放会话。
// 上游凭证不透传前端，事件桥 / 播放控制复用 BaseContext。

import type { BaseContext } from '../../playerSession'
import type { EngineAdapter } from '../../playerSource'
import { toMediaUrl } from '@/api/client'
import {
  OpenSession,
  CloseSession,
} from '@bindings/github.com/Guang1234567/hong-guo-player-com.phoenix.read/vffgobinding'

/** 创建 vffgo 直喂引擎适配器。 */
export function createVffgoEngine(ctx: BaseContext): EngineAdapter {
  const video = ctx.video

  // 会话句柄：OpenSession 返回的 token，cleanup 时交后端 CloseSession 释放 listener。
  let token = ''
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
    if (!ctx.stream.token) {
      throw new Error('vffgo: missing stream token')
    }
    startSec = startSeconds

    // RPC 建会话：后端按主表 entry 快照开独立随机端口子 mux。
    const info = await OpenSession(ctx.stream.token)
    if (ctx.destroyed) {
      // 等待会话期间已被 dispose：刚建立的会话立即释放，不挂媒体源。
      if (info.token) void CloseSession(info.token)
      throw new Error('vffgo: disposed during open session')
    }

    token = info.token
    video.preload = 'auto'
    video.addEventListener('loadedmetadata', onLoadedMetadataOnce)
    // media_url 已是 http://127.0.0.1:<port>/<token> 绝对地址，toMediaUrl 原样返回。
    video.src = toMediaUrl(info.media_url)
    video.load()
    ctx.bridgeVideoEvents()
  }

  function seekTo(sec: number): void {
    ctx.seekTo(sec)
  }

  function cleanup(): void {
    video.removeEventListener('loadedmetadata', onLoadedMetadataOnce)
    if (token) {
      void CloseSession(token)
      token = ''
    }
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
