// 引擎适配器层（函数式）。
//
// 各 vffmse MSE 引擎工厂返回 playerSession 的 EngineAdapter 对象，接管自身的 SourceBuffer、
// 分片泵、seek、缓冲回收、失败重试与私有事件绑定；会话外壳只做薄委托，不感知双轨 / 单轨、
// 窗口预取等实现细节。私有状态收进工厂闭包。

// --- 引擎类型 ---------------------------------------------------------------

/**
 * 播放引擎类型：直喂（vff 库 remux offset 口径 / vmp4 纯 Go 全局轴，<video>.src 直喂）；
 * vffmse 后端分段 MSE（单 sb / 双 sb）/ 全局轴变体 / 纯 Go / 纯 TS。
 */
export type PlayerMode =
  | 'vff'
  | 'vmp4'
  | 'vffgo'
  | 'vffmse'
  | 'vffmse-dual'
  | 'vffmse-global'
  | 'vffmse-dual-global'
  | 'vffmse-dual-global-go'
  | 'vffmse-dual-global-ts'

// --- 错误类型（保留 class：instanceof 判断依赖原型链） -----------------------

export class MseSessionUnsupportedError extends Error {
  constructor(message: string, playerMode: PlayerMode) {
    super(message)
    this.name = `${playerMode}MseSessionUnsupportedError`
  }
}

// --- 引擎适配器接口 ----------------------------------------------------------

/**
 * 引擎适配器：各 source 工厂产出，接管自身的 SourceBuffer、分片泵、seek、缓冲回收与私有监听。
 * 会话外壳只负责把 BasePlayerSession 调用委托给上下文与适配器，不感知双轨 / 单轨、窗口预取等细节。
 */
export interface EngineAdapter {
  readonly mode: PlayerMode
  readonly isBlobMode: boolean

  /** 开始播放，可选从 startSec 起播；内部完成 MS/SB/init/泵/兜底。 */
  start(startSec?: number): Promise<void>
  /**
   * 显式 seek 到指定秒。MSE 分片流里目标不在缓冲段内时，浏览器会把 currentTime 当场
   * 钳回最近可播点，因此不能靠「先赋值 currentTime 再从 seeking 事件读目标」；引擎应
   * 直接记住目标秒、清缓冲按秒回源，待目标被新片覆盖后再拨播放头。直喂流由适配器内部
   * 回退原生 currentTime 赋值（可 Range 全量流用）。
   */
  seekTo(sec: number): void
  /** 释放引擎私有资源（SB / MediaSource / objectUrl / 私有监听）。 */
  cleanup(): void
}
