// vffgo 直喂会话工厂（薄外壳）。
//
// 资格判定复用通用直喂口径：非独立音轨、无独立音轨分流、编码可播、未被后端标记不可代理。
// vffgo 媒体地址来自 HTTP 控制面：vffgoOpenSession(stream.token) 按主表 entry 快照开独立随机端口子 mux，
// 不读 stream.vffgo_url（该字段不补）。私有编排见 engine.ts，本工厂只装配共享上下文。

import type { StreamOption } from '@/api/client'
import { isUnsupportedCodec } from '@/api/client'
import type { BasePlayerSession } from '../../playerSession'
import { createPlayerSession, createBaseContext } from '../../playerSession'
import { createVffgoEngine } from './engine'

/** 通用直喂资格：编码 / 代理 / 分流校验。 */
function directPlayable(stream: StreamOption): boolean {
  if (stream.has_separate_audio) return false
  if (stream.audio_url) return false
  if (stream.proxy_supported === false) return false
  if (isUnsupportedCodec(stream.codec)) return false
  return true
}

/** vffgo 资格：直喂口径可播，且流上带可查表钥匙 token。控制面走 HTTP，不依赖 Wails 原生桥。 */
export function canAttemptVffgo(stream: StreamOption): boolean {
  return directPlayable(stream) && !!stream.token
}

/** 创建 vffgo 直喂会话实例。 */
export function createVffgoPlayer(
  video: HTMLVideoElement,
  stream: StreamOption,
): BasePlayerSession {
  return createPlayerSession(
    () => createBaseContext(video, stream),
    (ctx) => createVffgoEngine(ctx),
  )
}
