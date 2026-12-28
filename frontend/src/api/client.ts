export interface SeriesSummary {
  id: string
  title: string
  description?: string
  cover_url?: string
  episode_count?: number
  author?: string
  category?: string
  score?: string
  /** 作品格式标签：漫剧 / 真人短剧。 */
  format?: string
  /** 同原著归组键：复合组 `album:<专辑id>`，单部 solo `item:<条目id>`；每条都带组键。 */
  group_key: string
  /** 合集内季序号（从 1 起），仅「同原著不同版」栏目返回；缺失记 -1。 */
  season_index?: number
  /** 发布时间（RFC3339 字符串）；各季保留自身时间，折叠态组级时间由前端取置顶最新季。 */
  created_at?: string
}

export interface InfoRow {
  kind: number
  text: string
  schema?: string
}

export interface Novel {
  book_id: string
  title: string
  short_title?: string
  status: number
  tags?: string[]
  reads?: number
  cover_url?: string
}

export interface Series extends SeriesSummary {
  status?: number
  pay_type?: number
  content_type?: number
  platform?: number
  heat?: number
  play_count?: number
  follow_count?: number
  digg_count?: number
  created_at?: string
  right_text?: string
  subtitles?: string[]
  is_multi_season?: boolean
  season_index?: number
  related_album_id?: string
  novel?: Novel
  rows?: InfoRow[]
}

export interface Episode {
  id: string
  series_id: string
  number: number
  title?: string
  duration_seconds?: number
  playable: boolean
  vertical?: boolean
  is_new?: boolean
  cover_url?: string
  comment_count?: number
  digg_count?: number
}

export interface Page<T> {
  items: T[]
  cursor?: string
  has_more: boolean
}

export interface Season {
  series_id: string
  title?: string
  index?: number
  cover_url?: string
  episode_count?: number
  status?: number
  score?: string
  format?: string
  created_at?: string
}

export interface Album {
  id: string
  title?: string
  description?: string
  cover_url?: string
  season_count?: number
  seasons?: Season[]
}

export interface Recommend {
  cell_title?: string
  items: SeriesSummary[]
}

export interface Danmaku {
  id: string
  text: string
  offset_ms: number
  likes?: number
  plus_ones?: number
}

export interface DanmakuResponse {
  items: Danmaku[]
  total?: number
}

export interface Comment {
  id: string
  author: string
  avatar_url?: string
  text: string
  created_at?: string
  likes?: number
  reply_count?: number
  score?: string
  reply_to?: string
}

export interface CommentPage {
  items: Comment[]
  total: number
  cursor?: string
  has_more: boolean
  score?: string
  score_count?: number
}

export interface Suggestion {
  /** 搜索框展示文本。 */
  text: string
  /** 直达目标：word_type=2 时为 series_id；其余为搜索词或合集/分类 id。 */
  keyword?: string
  /**
   * 上游 word_type：2=单部剧集直达（series_id）；1=通用词/合集；4=题材分类。
   * 另有演员类（actor_name/short_play_actor）本批未出现。
   */
  kind?: number
}

export interface HotItem {
  position: number
  series_id: string
  title: string
  cover_url?: string
  episode_count?: number
  search_score?: string
  heat?: string
  tag?: string
}

export interface HotTopic {
  id: string
  title: string
  query?: string
  heat?: string
}

export interface HotBoard {
  name: string
  items?: HotItem[]
  topics?: HotTopic[]
}

export interface HotSearch {
  guesses?: HotItem[]
  boards?: HotBoard[]
}

export interface RankBoard {
  id: string
  name: string
  selected?: boolean
}

export interface RankContent {
  id: string
  name: string
  selected?: boolean
  boards: RankBoard[]
}

export interface RankChange {
  kind: number
  places?: number
}

export interface RankItem {
  rank?: number
  position?: number
  promoted?: boolean
  series_id?: string
  title?: string
  cover_url?: string
  score?: string
  episode_count?: number
  actor?: string
  actor_id?: string
  user_id?: string
  avatar_url?: string
  intro?: string
  details?: string[]
  change?: RankChange
}

export interface ShortRanking {
  contents: RankContent[]
  content: string
  board: string
  version?: string
  items: RankItem[]
  has_more: boolean
  cursor?: string
}

export interface FilterOption {
  name: string
  value: string
}

export interface FilterRow {
  key: string
  name: string
  options: FilterOption[]
}

export interface NewRelease {
  series_id: string
  title: string
  description?: string
  cover_url?: string
  episode_count?: number
  online: boolean
  publish_at?: string
  categories?: string[]
  heat?: string
  note?: string
}

export interface NewReleasePage {
  date?: string
  dates?: string[]
  items: NewRelease[]
  has_more: boolean
  cursor?: string
}

export interface Person {
  user_id: string
  name: string
  description?: string
  avatar_url?: string
  tags?: string[]
  labels?: string[]
  followers?: number
  likes?: number
}

export interface Work {
  series_id: string
  title: string
  description?: string
  cover_url?: string
  episode_count?: number
  tags?: string[]
  heat?: number
  plays?: number
}

export interface StreamOption {
  token: string
  definition: string
  quality?: string
  codec?: string
  width?: number
  height?: number
  bitrate?: number
  size?: number
  protected: boolean
  proxy_supported?: boolean
  has_separate_audio?: boolean
  direct_url?: string
  backup_url?: string
  audio_url?: string
  key_hex?: string
  play_url: string
  download_url: string
  /** 方案 B 虚拟可寻址 MP4：后端按需回源解密，原生 <video>.src 直喂，支持原生 Range 拖动。 */
  vmp4_url?: string
  /** vff（ffmpeg 库）路线：库内解密 + 库内 remux 成 fMP4，原生 <video>.src 直喂；与 vmp4 并行可切换。 */
  vff_url?: string
  /** vffmse 路线：后端 libavformat demux，按需按秒 seek 读出 fMP4 分片，前端 MSE appendBuffer；与 vmp4/vff 同级并行。 */
  vffmse_url?: string
}

export interface PlaybackInfo {
  episode_id: string
  video_id?: string
  duration_seconds?: number
  expires_at?: number
  protected: boolean
  ffmpeg_available: boolean
  /** vff 库绑定是否就绪（dll 可加载）；false/缺省时前端只走 vmp4。 */
  vff_available?: boolean
  /** vffmse 绑定是否就绪；与 vff 同根 dll，独立字段便于未来解耦。 */
  vffmse_available?: boolean
  default_token?: string
  streams: StreamOption[]
}

export interface ServerStatus {
  ok: boolean
  ffmpeg_available: boolean
  signer_mode: 'builtin' | 'remote'
  signer_url?: string
  has_signer_token?: boolean
  cache_files: number
  cache_bytes: number
  media_base?: string
}

export class ApiError extends Error {
  code: string
  status: number
  constructor(code: string, message: string, status: number) {
    super(message)
    this.code = code
    this.status = status
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, init)
  const text = await res.text()
  let data: any = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      if (!res.ok) throw new ApiError('HTTP_ERROR', text, res.status)
    }
  }
  if (!res.ok) {
    const code = data?.error?.code || 'HTTP_ERROR'
    const message = data?.error?.message || `请求失败 (HTTP ${res.status})`
    throw new ApiError(code, message, res.status)
  }
  return data as T
}

function qs(params: Record<string, string | number | undefined | null>): string {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && String(v) !== '') {
      sp.set(k, String(v))
    }
  }
  const s = sp.toString()
  return s ? `?${s}` : ''
}

// 裸 TCP 媒体基址（后端下发，如 http://127.0.0.1:7788）。生产 Wails 窗口内
// <video> 走自定义 scheme 桥接会挂起，故把媒体源改指到这个本地裸地址；为空则回退相对路径。
let mediaBase = ''

export function setMediaBase(base?: string) {
  mediaBase = (base || '').replace(/\/+$/, '')
}

// toMediaUrl 把后端给的相对媒体路径拼成可直接喂给 <video>.src 的地址。
// 仅在嵌入窗口（wails.localhost scheme）下加裸 TCP 前缀；dev / 系统浏览器保持相对路径。
export function toMediaUrl(path?: string): string {
  if (!path) return path || ''
  if (/^https?:\/\//i.test(path)) return path
  if (location.hostname === 'wails.localhost' && mediaBase) return mediaBase + path
  return path
}

export const api = {
  status: () => request<ServerStatus>('/api/status'),
  updateSigner: (signer_url: string, signer_token = '') =>
    request<{ ok: boolean; signer_mode: string; signer_url: string; message: string }>('/api/settings/signer', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ signer_url, signer_token }),
    }),
  resetDevice: () => request<{ ok: boolean; message: string }>('/api/device/reset', { method: 'POST' }),
  clearCache: () => request<{ ok: boolean }>('/api/cache/clear', { method: 'POST' }),
  resetRoute: (family: string) => request<{ ok: boolean }>(`/api/reset/${family}`, { method: 'POST' }),

  // vffgo 会话控制面：建会话（开独立随机端口子 mux，返回媒体绝对地址与会话 token）/ 释放会话。
  // 走 HTTP 而非 Wails binding，纯浏览器环境同样可用。
  vffgoOpenSession: (token: string) =>
    request<{ token: string; media_url: string }>(`/api/vffgo/open_session/${encodeURIComponent(token)}`),
  vffgoCloseSession: (token: string) =>
    request<{ ok: boolean }>(`/api/vffgo/close_session/${encodeURIComponent(token)}`, { method: 'POST' }),

  discover: (channel = '推荐', cursor = '', refresh = false) =>
    request<Page<SeriesSummary>>(`/api/discover${qs({ channel, cursor, refresh: refresh ? 1 : undefined })}`),

  search: (q: string, opts?: { cursor?: string; filters?: string[]; tab?: string }) =>
    request<Page<SeriesSummary>>(
      `/api/search${qs({
        q,
        cursor: opts?.cursor,
        tab: opts?.tab,
        filters: opts?.filters?.join(','),
      })}`,
    ),

  suggest: (prefix: string) =>
    request<{ items: Suggestion[] }>(`/api/search/suggest${qs({ prefix })}`),

  hotSearch: () => request<HotSearch>('/api/search/hot'),
  searchCues: () => request<{ items: string[] }>('/api/search/cues'),

  newReleases: (date = '', cursor = '') =>
    request<NewReleasePage>(`/api/new-releases${qs({ date, cursor })}`),

  shortRank: (content = '', board = '', cursor = '') =>
    request<ShortRanking>(`/api/rank${qs({ content, board, cursor })}`),

  filterPanel: (genre = '') =>
    request<{ rows: FilterRow[] }>(`/api/filter/panel${qs({ genre })}`),

  shortFilter: (selections: Record<string, string[]>, cursor = '') =>
    request<Page<SeriesSummary>>('/api/filter', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ selections, cursor }),
    }),

  seriesDetail: (id: string) =>
    request<{ series: Series; episodes: Episode[] }>(`/api/series/${encodeURIComponent(id)}`),

  seasons: (id: string) =>
    request<Album>(`/api/series/${encodeURIComponent(id)}/seasons`),

  recommend: (id: string) =>
    request<Recommend>(`/api/series/${encodeURIComponent(id)}/recommend`),

  adaptations: (id: string) =>
    request<{ items: SeriesSummary[] }>(`/api/series/${encodeURIComponent(id)}/adaptations`),

  danmaku: (seriesId: string, episodeId: string) =>
    request<DanmakuResponse>(
      `/api/series/${encodeURIComponent(seriesId)}/episodes/${encodeURIComponent(episodeId)}/danmaku?all=1`,
    ),

  episodeComments: (seriesId: string, episodeId: string, cursor = '') =>
    request<CommentPage>(
      `/api/series/${encodeURIComponent(seriesId)}/episodes/${encodeURIComponent(episodeId)}/comments${qs({ cursor })}`,
    ),

  seriesComments: (seriesId: string, cursor = '') =>
    request<CommentPage>(
      `/api/series/${encodeURIComponent(seriesId)}/comments${qs({ cursor })}`,
    ),

  episodeCommentReplies: (seriesId: string, episodeId: string, commentId: string, cursor = '') =>
    request<CommentPage>(
      `/api/series/${encodeURIComponent(seriesId)}/episodes/${encodeURIComponent(episodeId)}/comments/${encodeURIComponent(commentId)}/replies${qs({ cursor })}`,
    ),

  seriesCommentReplies: (seriesId: string, commentId: string, cursor = '') =>
    request<CommentPage>(
      `/api/series/${encodeURIComponent(seriesId)}/comments/${encodeURIComponent(commentId)}/replies${qs({ cursor })}`,
    ),

  person: (id: string) => request<Person>(`/api/person/${encodeURIComponent(id)}`),

  personWorks: (id: string, cursor = '') =>
    request<Page<Work>>(`/api/person/${encodeURIComponent(id)}/works${qs({ cursor })}`),

  resolvePlayback: (episodeId: string, seriesId?: string, refresh = false) => {
    const qs: string[] = [];
    if (refresh) qs.push('refresh=1');
    if (seriesId) qs.push(`series=${encodeURIComponent(seriesId)}`);
    const q = qs.length ? `?${qs.join('&')}` : '';
    return request<PlaybackInfo>(`/api/episodes/${encodeURIComponent(episodeId)}/play${q}`);
  },

  // 后端写盘下载：整集解密后落到本机 Downloads 目录，返回保存路径。
  // 与 <video> 媒体源一样走裸 TCP 基址，绕开 Windows scheme 桥接（长阻塞请求不会被其缓冲/挂起）。
  downloadEpisode: (
    token: string,
    meta: { title: string; seriesId: string; ep: string; episode: string },
  ) =>
    request<{ ok: boolean; path: string }>(
      toMediaUrl(`/api/download/${encodeURIComponent(token)}${qs({
        title: meta.title,
        series_id: meta.seriesId,
        ep: meta.ep,
        episode: meta.episode,
      })}`),
    ),
}

export function formatCount(n?: number): string {
  if (!n || n <= 0) return ''
  if (n >= 100_000_000) return `${(n / 100_000_000).toFixed(1)}亿`
  if (n >= 10_000) return `${(n / 10_000).toFixed(1)}万`
  return String(n)
}

export function formatDuration(sec?: number): string {
  if (!sec || sec <= 0) return ''
  const m = Math.floor(sec / 60)
  const s = Math.floor(sec % 60)
  return `${m}:${String(s).padStart(2, '0')}`
}

/** 评论相对时间：刚刚 / n分钟前 / n小时前 / n天前 / 日期。零时间返回空。 */
export function formatAgo(iso?: string): string {
  if (!iso || iso.startsWith('0001-')) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  const diff = Date.now() - t.getTime()
  if (diff < 60_000) return '刚刚'
  const minutes = Math.floor(diff / 60_000)
  if (minutes < 60) return `${minutes}分钟前`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}小时前`
  const days = Math.floor(hours / 24)
  if (days < 30) return `${days}天前`
  const d = t
  const md = `${d.getMonth() + 1}月${d.getDate()}日`
  if (d.getFullYear() === new Date().getFullYear()) return md
  return `${d.getFullYear()}-${md}`
}

/** 剧集发布日期：同年 M月D日，跨年 YYYY-MM-DD；零时间/非法返回空。 */
export function formatDateLabel(iso?: string): string {
  if (!iso || iso.startsWith('0001-')) return ''
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  const md = `${t.getMonth() + 1}月${t.getDate()}日`
  if (t.getFullYear() === new Date().getFullYear()) return md
  const mm = String(t.getMonth() + 1).padStart(2, '0')
  const dd = String(t.getDate()).padStart(2, '0')
  return `${t.getFullYear()}-${mm}-${dd}`
}

export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`
  return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} GB`
}

/**
 * bytevc2/bvc2 是服务端下发的私有 App 解码编码，浏览器 MSE 与后端 ffmpeg
 * 都没有对应解码器，两种播放模式都无法解码，需要回退到其他清晰度。
 */
export function isUnsupportedCodec(codec?: string): boolean {
  const c = (codec || '').toLowerCase()
  return c.includes('bvc2') || c.includes('bytevc2')
}

export function streamPlayable(stream: StreamOption | null | undefined): boolean {
  if (!stream) return false
  if (isUnsupportedCodec(stream.codec)) return false
  // 后端显式标记不可代理时同样视为不可播
  if (stream.proxy_supported === false) return false
  return true
}

/**
 * 该流是否必须经过服务端 ffmpeg：CENC 加密带 key，或音视频分离需合并。
 * 明文单文件可由后端直接透传（proxyClearStream），不依赖 ffmpeg。
 * 口径与后端 service.go 的 needsFFmpeg 判定保持一致。
 */
export function streamNeedsFFmpeg(stream: StreamOption | null | undefined): boolean {
  if (!stream) return false
  return (stream.protected && !!stream.key_hex) || !!stream.audio_url
}

/** remux 后端路线偏好：vff 走 ffmpeg 库，vmp4 走纯 Go；缺另一路线时回退。默认纯 Go。 */
export type RemuxRoute = 'vff' | 'vmp4'

export interface RemuxPick {
  route: 'vff' | 'vmp4'
  url: string
}

/**
 * 在两条后端 remux 直喂路线间选一条。两条都是原生 <video>.src 直喂：vff 走 ffmpeg 库
 * （libavformat/libavcodec），vmp4 走纯 Go。偏好 vff 但该流无 vff_url 时回退 vmp4，反之亦然。
 */
export function pickRemuxRoute(
  stream: StreamOption | null | undefined,
  pref: RemuxRoute,
): RemuxPick | null {
  if (!stream) return null
  const hasVff = !!stream.vff_url
  const hasVmp4 = !!stream.vmp4_url
  if (!hasVff && !hasVmp4) return null
  if (pref === 'vff' && hasVff) return { route: 'vff', url: stream.vff_url! }
  if (hasVmp4) return { route: 'vmp4', url: stream.vmp4_url! }
  return { route: 'vff', url: stream.vff_url! }
}

export function proxyImg(url?: string): string {
  if (!url) return ''
  if (url.startsWith('/api/img')) return url
  if (/^https?:\/\//i.test(url)) {
    return `/api/img?url=${encodeURIComponent(url)}`
  }
  return url
}
