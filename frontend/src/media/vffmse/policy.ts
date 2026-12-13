// Policy 层：可插拔的解码 / 缓冲 / seek 决策接口。
//
// Engine 只依赖本接口，不内置预取、淘汰、重试、EoS 规则；首任实现 MpvDemuxPolicy
// 照搬 mpv demux 决策（见 mpvPolicy.ts），未来可平行替换为 VlcDemuxPolicy 等其它
// 策略，Engine 与 Transport 不动。形态乙下没有段表，所有判定都按「秒」进行。

export interface DemuxPolicy {
  /**
   * 是否仍需向前预取：前缓冲尾部距播放头不足预读下限（mpv min_secs）时继续取片。
   * @param now 当前播放头秒
   * @param bufferedEnd 当前前缓冲尾部秒
   */
  shouldPrefetchAhead(now: number, bufferedEnd: number): boolean

  /** 缓冲淘汰下界：早于该秒的缓冲可被回收（mpv 后向保留窗口）。 */
  evictCutoff(now: number): number

  /** 单片拉取 / 追加失败的最大重试次数（mpv demux 无线程级片重试，此为网络层保守值）。 */
  maxRetries(): number

  /** 第 attempt 次失败后的退避毫秒（线性递增基数）。 */
  backoffMs(attempt: number): number

  /**
   * 是否可以结束流（endOfStream）：前缓冲已补到接近整集时长，且播放头被缓冲覆盖。
   * @param now 当前播放头秒
   * @param bufferedEnd 前缓冲尾部秒
   * @param durationSec 整集时长秒；<=0 表示时长未知，保守不判结束。
   */
  shouldEnded(now: number, bufferedEnd: number, durationSec: number): boolean
}
