package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
	"github.com/beilunyang/openhongguo/sdk/model"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/hgcomment"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media"
)

// Server holds the SDK client, media service, and HTTP handlers.
type Server struct {
	mu           sync.RWMutex
	client       *sdk.Client
	profilePath  string
	settingsPath string
	signerURL    string
	signerToken  string
	deviceResets int
	mediaBase    string

	media  *media.Service
	cache  *ttlCache
	logger *log.Logger

	comments *hgcomment.Client
}

// Config configures the API Server.
type Config struct {
	ProfilePath  string
	SettingsPath string
	SignerURL    string
	SignerToken  string
	DeviceResets int
	// MediaBase 是裸 TCP 媒体基址（如 http://127.0.0.1:7788），用于生产 scheme 下
	// 把 <video> 媒体源绕开 Wails 自定义 scheme 桥接；为空表示浏览器访问服务已关闭，
	// 前端回退相对路径。
	MediaBase string
	Media     *media.Service
	Logger    *log.Logger
}

type persistedSettings struct {
	SignerURL   string `json:"signer_url,omitempty"`
	SignerToken string `json:"signer_token,omitempty"`
}

// NewServer creates a new API server backed by openhongguo SDK.
func NewServer(cfg Config) (*Server, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}
	resets := cfg.DeviceResets
	if resets <= 0 {
		resets = 3
	}
	s := &Server{
		profilePath:  cfg.ProfilePath,
		settingsPath: cfg.SettingsPath,
		signerURL:    strings.TrimSpace(cfg.SignerURL),
		signerToken:  strings.TrimSpace(cfg.SignerToken),
		deviceResets: resets,
		mediaBase:    strings.TrimSpace(cfg.MediaBase),
		media:        cfg.Media,
		cache:        newTTLCache(512),
		logger:       logger,
		comments:     hgcomment.NewClient(cfg.ProfilePath),
	}
	// Load persisted signer settings if env/flag did not override them.
	if s.signerURL == "" && s.settingsPath != "" {
		s.loadSettings()
	}
	if err := s.rebuildClient(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) rebuildClient() error {
	opts := sdk.Options{
		RetryAttempts: 3,
		DeviceResets:  sdk.Int(s.deviceResets),
		Logger:        s.logger,
		SignerURL:     s.signerURL,
		SignerToken:   s.signerToken,
	}
	// 注入捕获 Transport：镜像主路径播放响应原始 JSON，供应用层 fplay 兜底读取
	// 内嵌 fallback_api；不改 SDK 源码。
	if s.media != nil {
		opts.Transport = s.media.CaptureTransport(nil)
	}
	client, err := adapters.NewClient(s.profilePath, opts)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.client = client
	s.mu.Unlock()
	return nil
}

func (s *Server) getClient() *sdk.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.client
}

// RegisterRoutes attaches all /api/* routes onto mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("POST /api/settings/signer", s.handleUpdateSigner)
	mux.HandleFunc("POST /api/device/reset", s.handleResetDevice)
	mux.HandleFunc("POST /api/cache/clear", s.handleClearCache)
	mux.HandleFunc("POST /api/reset/{family}", s.handleResetRoute)
	mux.HandleFunc("GET /api/img", s.handleImageProxy)

	// Discovery & Search
	mux.HandleFunc("GET /api/discover", s.handleDiscover)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/search/suggest", s.handleSuggest)
	mux.HandleFunc("GET /api/search/hot", s.handleHotSearch)
	mux.HandleFunc("GET /api/search/cues", s.handleSearchCues)
	mux.HandleFunc("GET /api/new-releases", s.handleNewReleases)

	// Rank & Filter
	mux.HandleFunc("GET /api/rank", s.handleShortRank)
	mux.HandleFunc("GET /api/filter/panel", s.handleFilterPanel)
	mux.HandleFunc("POST /api/filter", s.handleShortFilter)

	// Series, Episodes, Seasons, Recommendations, Danmaku
	mux.HandleFunc("GET /api/series/{id}", s.handleSeriesDetail)
	mux.HandleFunc("GET /api/series/{id}/seasons", s.handleSeasons)
	mux.HandleFunc("GET /api/series/{id}/recommend", s.handleSeriesRecommend)
	mux.HandleFunc("GET /api/series/{id}/adaptations", s.handleAdaptations)
	mux.HandleFunc("GET /api/series/{seriesId}/episodes/{episodeId}/danmaku", s.handleDanmaku)

	// Comments / replies
	mux.HandleFunc("GET /api/series/{seriesId}/episodes/{episodeId}/comments", s.handleEpisodeComments)
	mux.HandleFunc("GET /api/series/{seriesId}/comments", s.handleSeriesComments)
	mux.HandleFunc("GET /api/series/{seriesId}/episodes/{episodeId}/comments/{commentId}/replies", s.handleEpisodeCommentReplies)
	mux.HandleFunc("GET /api/series/{seriesId}/comments/{commentId}/replies", s.handleSeriesCommentReplies)

	// Person / Actor
	mux.HandleFunc("GET /api/person/{id}", s.handlePerson)
	mux.HandleFunc("GET /api/person/{id}/works", s.handlePersonWorks)

	// Playback & Media Stream
	mux.HandleFunc("GET /api/episodes/{id}/play", s.handleResolvePlayback)
	mux.HandleFunc("GET /api/stream/{token}", s.handleStream)
	// 方案 B 虚拟可寻址 MP4：原生 <video>.src 直喂，按需 Range 回源解密。
	mux.HandleFunc("GET /api/vmp4/play/{token}", s.handleVMP4Play)
	mux.HandleFunc("GET /api/vmp4/download/{token}", s.handleVMP4Download)
	// vff ffmpeg 库路线：库内解密 + 库内 remux 成 fMP4 流，与 vmp4 并行可切换。
	mux.HandleFunc("GET /api/vff/play/{token}", s.handleVFFPlay)
	// vffgo 纯 Go 直喂：独立随机端口子 mux，控制面会话建立/释放。与 Wails binding 并列两出口。
	mux.HandleFunc("GET /api/vffgo/open/{token}", s.handleVffgoOpen)
	mux.HandleFunc("POST /api/vffgo/close/{token}", s.handleVffgoClose)
	// vffmse 路线：后端 libavformat demux，按需 seek 读出 fMP4 分片，前端 MSE
	// appendBuffer；与 vmp4/vff 同级并行。两入口：init 段、play（seek_tick 刻度 / seek_pts 秒）。
	mux.HandleFunc("GET /api/vffmse/{token}/init", s.handleVffMseInit)
	mux.HandleFunc("GET /api/vffmse/{token}/play", s.handleVffMsePlay)
	// vffmse dual（双 sb）路线：分轨双块出口，与上方混装单 sb 出口并存（节奏 2 并行），
	// 前端双 SourceBuffer 接线后切换；/dual_init 双 init、/dual_play 双分片。
	mux.HandleFunc("GET /api/vffmse/{token}/dual_init", s.handleVffMseDualInit)
	mux.HandleFunc("GET /api/vffmse/{token}/dual_play", s.handleVffMseDualPlay)
	// vffmse 全局连续轴通路：分片 tfdt 回写整集绝对位置，前端 offset 恒 0；单 SB / 双 SB 各一对。
	mux.HandleFunc("GET /api/vffmse/{token}/global_init", s.handleVffMseSingleGlobalInit)
	mux.HandleFunc("GET /api/vffmse/{token}/global_play", s.handleVffMseSingleGlobalPlay)
	mux.HandleFunc("GET /api/vffmse/{token}/dual_global_init", s.handleVffMseDualGlobalInit)
	mux.HandleFunc("GET /api/vffmse/{token}/dual_global_play", s.handleVffMseDualGlobalPlay)
	// 纯 Golang 双 SB 全局轴通路：静态表定位 + 按需 Range 回源解密 + 纯 Go 组 fMP4，不依赖 ffmpeg。
	mux.HandleFunc("GET /api/vffmse/{token}/dual_global_go_init", s.handleVffMseDualGlobalGoInit)
	mux.HandleFunc("GET /api/vffmse/{token}/dual_global_go_play", s.handleVffMseDualGlobalGoPlay)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	files, bytesCount := s.media.CacheStats()
	s.mu.RLock()
	signerURL := s.signerURL
	hasToken := s.signerToken != ""
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"ffmpeg_available": s.media.FFmpegAvailable(),
		"signer_mode":      signerMode(signerURL),
		"signer_url":       signerURL,
		"has_signer_token": hasToken,
		"cache_files":      files,
		"cache_bytes":      bytesCount,
		"media_base":       s.mediaBase,
	})
}

func (s *Server) handleUpdateSigner(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SignerURL   string `json:"signer_url"`
		SignerToken string `json:"signer_token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "无效的配置参数")
		return
	}
	newURL := strings.TrimSpace(req.SignerURL)
	newToken := strings.TrimSpace(req.SignerToken)
	if newURL != "" {
		u, err := url.Parse(newURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeError(w, http.StatusBadRequest, "INVALID_OPTIONS", "签名服务地址必须是有效的 http(s) URL")
			return
		}
	}

	s.mu.Lock()
	oldURL, oldToken := s.signerURL, s.signerToken
	s.signerURL = newURL
	s.signerToken = newToken
	s.mu.Unlock()

	if err := s.rebuildClient(); err != nil {
		s.mu.Lock()
		s.signerURL, s.signerToken = oldURL, oldToken
		s.mu.Unlock()
		writeSDKError(w, err)
		return
	}
	s.saveSettings(persistedSettings{SignerURL: newURL, SignerToken: newToken})
	msg := "已切换为内置 Go 签名"
	if newURL != "" {
		msg = "已切换为外置签名服务：" + newURL
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"signer_mode": signerMode(newURL),
		"signer_url":  newURL,
		"message":     msg,
	})
}

func (s *Server) loadSettings() {
	raw, err := os.ReadFile(s.settingsPath)
	if err != nil {
		return
	}
	var cfg persistedSettings
	if json.Unmarshal(raw, &cfg) == nil {
		s.signerURL = strings.TrimSpace(cfg.SignerURL)
		s.signerToken = strings.TrimSpace(cfg.SignerToken)
	}
}

func (s *Server) saveSettings(cfg persistedSettings) {
	if s.settingsPath == "" {
		return
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.settingsPath, b, 0o600)
}

func signerMode(url string) string {
	if url != "" {
		return "remote"
	}
	return "builtin"
}

func (s *Server) handleResetDevice(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if err := s.getClient().ResetDevice(ctx); err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "匿名设备已重置并重新注册"})
}

func (s *Server) handleClearCache(w http.ResponseWriter, r *http.Request) {
	s.cache.Clear()
	if err := s.media.ClearCache(); err != nil {
		writeError(w, http.StatusInternalServerError, "CACHE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleResetRoute 回收指定路线族的易变状态（会话/计划表/内存缓存），供前端切换到其他模式
// 后调用。族名：vffgo / vmp4 / vff / vffmse；非法族名返回 400。
func (s *Server) handleResetRoute(w http.ResponseWriter, r *http.Request) {
	family := r.PathValue("family")
	switch family {
	case "vffgo", "vmp4", "vff", "vffmse":
	default:
		writeError(w, http.StatusBadRequest, "UNKNOWN_ROUTE", "unknown route family: "+family)
		return
	}
	s.media.ResetRoute(family)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) loadDiscoverFirstPage(ctx context.Context, ch string) (*sdk.Page[model.SeriesSummary], error) {
	p1, err := s.getClient().Discover(ctx, sdk.DiscoverOptions{Channel: ch})
	if err != nil {
		return nil, err
	}
	// Only top up synchronously when the first page is unusually sparse (< 6 items),
	// avoiding an extra serial upstream round-trip (~2-3s) on normal pages.
	if len(p1.Items) < 6 && p1.HasMore && p1.Cursor != "" {
		if p2, err2 := s.getClient().Discover(ctx, sdk.DiscoverOptions{Channel: ch, Cursor: p1.Cursor}); err2 == nil && p2 != nil {
			seen := make(map[string]struct{}, len(p1.Items))
			merged := make([]model.SeriesSummary, 0, len(p1.Items)+len(p2.Items))
			for _, it := range p1.Items {
				seen[it.ID] = struct{}{}
				merged = append(merged, it)
			}
			for _, it := range p2.Items {
				if _, dup := seen[it.ID]; !dup {
					seen[it.ID] = struct{}{}
					merged = append(merged, it)
				}
			}
			p1 = &sdk.Page[model.SeriesSummary]{
				Items:   merged,
				Cursor:  p2.Cursor,
				HasMore: p2.HasMore,
			}
		}
	}
	return p1, nil
}

// Warmup prefetches the default landing endpoints asynchronously
// after server startup so the first browser visits render instantaneously.
func (s *Server) Warmup() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		for _, ch := range []string{"推荐", "电影", "找剧", "真人剧", "漫剧", "经典"} {
			channel := ch
			if val, err := s.cache.GetOrLoad(ctx, "discover:"+channel+":", 3*time.Minute, false, func(ctx context.Context) (any, error) {
				return s.loadDiscoverFirstPage(ctx, channel)
			}); err == nil {
				if page, ok := val.(*sdk.Page[model.SeriesSummary]); ok && page.HasMore && page.Cursor != "" {
					// Pre-warm page 2 for the top 3 landing channels so the very first "换一批" is 0-wait.
					if channel == "推荐" || channel == "电影" || channel == "找剧" {
						s.prefetchDiscoverNext(channel, page.Cursor)
					}
				}
			}
		}
		_, _ = s.cache.GetOrLoad(ctx, "rank:::", 5*time.Minute, false, func(ctx context.Context) (any, error) {
			return s.getClient().ShortRank(ctx, sdk.ShortRankQuery{})
		})
		_, _ = s.cache.GetOrLoad(ctx, "cues", 30*time.Minute, false, func(ctx context.Context) (any, error) {
			return s.getClient().SearchCues(ctx)
		})
	}()
}

// prefetchDiscoverNext asynchronously warms the next cursor page into s.cache
// right after a user consumes the current page (read-ahead cache, ~15KB/page).
func (s *Server) prefetchDiscoverNext(ch, cursor string) {
	if cursor == "" {
		return
	}
	key := "discover:" + ch + ":" + cursor
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = s.cache.GetOrLoad(ctx, key, 3*time.Minute, false, func(ctx context.Context) (any, error) {
			return s.getClient().Discover(ctx, sdk.DiscoverOptions{Channel: ch, Cursor: cursor})
		})
	}()
}

// PrefetchImages is intentionally a no-op when clients decode HEIC covers directly in the browser,
// keeping server CPU and outbound media bandwidth at zero.
func (s *Server) prefetchSummaryCovers(_ []model.SeriesSummary) {}

func (s *Server) prefetchRankCovers(_ []model.RankItem) {}

// handleImageProxy proxies cover/avatar images and transcodes HEIC to JPEG for browsers.
func (s *Server) handleImageProxy(w http.ResponseWriter, r *http.Request) {
	s.media.ServeImage(w, r, r.URL.Query().Get("url"))
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q := r.URL.Query()
	ch := strings.TrimSpace(q.Get("channel"))
	if ch == "" {
		ch = "推荐"
	}
	cursor := q.Get("cursor")
	force := q.Get("refresh") == "1"

	var page *sdk.Page[model.SeriesSummary]
	var err error
	cacheKey := "discover:" + ch + ":" + cursor
	if cursor == "" {
		var val any
		val, err = s.cache.GetOrLoad(ctx, cacheKey, 3*time.Minute, force, func(ctx context.Context) (any, error) {
			return s.loadDiscoverFirstPage(ctx, ch)
		})
		if err == nil {
			page = val.(*sdk.Page[model.SeriesSummary])
		}
	} else {
		var val any
		val, err = s.cache.GetOrLoad(ctx, cacheKey, 3*time.Minute, force, func(ctx context.Context) (any, error) {
			return s.getClient().Discover(ctx, sdk.DiscoverOptions{Channel: ch, Cursor: cursor})
		})
		if err == nil {
			page = val.(*sdk.Page[model.SeriesSummary])
		}
	}
	if err != nil {
		writeSDKError(w, err)
		return
	}
	// Read-ahead: warm the next cursor page in the background so subsequent "换一批" hits memory (~3ms).
	if page.HasMore && page.Cursor != "" {
		s.prefetchDiscoverNext(ch, page.Cursor)
	}
	s.prefetchSummaryCovers(page.Items)
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", "搜索关键词不能为空")
		return
	}
	pageSize := 20
	if ps, err := strconv.Atoi(q.Get("page_size")); err == nil && ps > 0 && ps <= 50 {
		pageSize = ps
	}
	var filters []string
	if rawFilters := strings.TrimSpace(q.Get("filters")); rawFilters != "" {
		for _, f := range strings.Split(rawFilters, ",") {
			if f = strings.TrimSpace(f); f != "" {
				filters = append(filters, f)
			}
		}
	}
	cacheKey := "search:" + query + ":" + q.Get("tab") + ":" + strings.Join(filters, ",") + ":" + q.Get("cursor") + ":" + strconv.Itoa(pageSize)
	val, err := s.cache.GetOrLoad(ctx, cacheKey, 2*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().Search(ctx, query, sdk.SearchOptions{
			Cursor:   q.Get("cursor"),
			PageSize: pageSize,
			Tab:      q.Get("tab"),
			Filters:  filters,
		})
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	page := val.(*sdk.Page[model.SeriesSummary])
	s.prefetchSummaryCovers(page.Items)
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	prefix := strings.TrimSpace(r.URL.Query().Get("prefix"))
	if prefix == "" {
		writeJSON(w, http.StatusOK, map[string]any{"items": []model.Suggestion{}})
		return
	}
	items, err := s.getClient().Suggest(ctx, prefix)
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleHotSearch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	val, err := s.cache.GetOrLoad(ctx, "hot-search", 10*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().HotSearch(ctx)
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, val)
}

func (s *Server) handleSearchCues(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	val, err := s.cache.GetOrLoad(ctx, "cues", 30*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().SearchCues(ctx)
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": val})
}

func (s *Server) handleNewReleases(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q := r.URL.Query()
	date, cursor := q.Get("date"), q.Get("cursor")
	val, err := s.cache.GetOrLoad(ctx, "new:"+date+":"+cursor, 10*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().NewReleases(ctx, sdk.NewReleaseQuery{Date: date, Cursor: cursor})
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	page := val.(*model.NewReleasePage)
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleShortRank(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q := r.URL.Query()
	content, board, cursor := q.Get("content"), q.Get("board"), q.Get("cursor")
	val, err := s.cache.GetOrLoad(ctx, "rank:"+content+":"+board+":"+cursor, 5*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().ShortRank(ctx, sdk.ShortRankQuery{
			Content: content,
			Board:   board,
			Cursor:  cursor,
		})
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	ranking := val.(*model.ShortRanking)
	s.prefetchRankCovers(ranking.Items)
	writeJSON(w, http.StatusOK, ranking)
}

func (s *Server) handleFilterPanel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	genre := r.URL.Query().Get("genre")
	val, err := s.cache.GetOrLoad(ctx, "filter-panel:"+genre, 30*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().ShortFilterPanel(ctx, genre)
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": val})
}

func (s *Server) handleShortFilter(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "无效的筛选参数")
		return
	}
	var req struct {
		Selections map[string][]string `json:"selections"`
		Cursor     string              `json:"cursor"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "无效的筛选参数")
		return
	}
	val, err := s.cache.GetOrLoad(ctx, "filter:"+string(rawBody), 3*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.getClient().ShortFilter(ctx, sdk.ShortFilterQuery{
			Selections: req.Selections,
			Cursor:     req.Cursor,
		})
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	page := val.(*model.ShortFilterPage)
	s.prefetchSummaryCovers(page.Items)
	writeJSON(w, http.StatusOK, page)
}

type episodeDTO struct {
	model.Episode
	DurationSeconds int `json:"duration_seconds,omitempty"`
}

// summaryDTO 在 SDK SeriesSummary 上补评分/热度文案；SDK 缓存模型不可改，
// 这里内嵌原结构再平铺附加字段，JSON 字段与上游保持一致。
type summaryDTO struct {
	model.SeriesSummary
	Score string `json:"score,omitempty"`
}

type recommendDTO struct {
	CellTitle string       `json:"cell_title,omitempty"`
	Items     []summaryDTO `json:"items"`
}

// seasonDTO 在 SDK Season 上补评分/热度/格式标签；口径与 summaryDTO 一致。
type seasonDTO struct {
	model.Season
	Score       string `json:"score,omitempty"`
	FormatLabel string `json:"format,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
}

// albumDTO 遮蔽内嵌 Album 的 Seasons，平铺为带 score 的季条目。
type albumDTO struct {
	model.Album
	Seasons []seasonDTO `json:"seasons,omitempty"`
}

// adaptationDTO 是「同原著不同版」栏目的一条改编作品。
// 只平铺卡片渲染与排序/分组必需字段；简介、封面过期时间、作者、分类、字数等不下发。
type adaptationDTO struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	CoverURL     string `json:"cover_url,omitempty"`
	EpisodeCount int    `json:"episode_count,omitempty"`
	Score        string `json:"score,omitempty"`
	Format       string `json:"format,omitempty"`
	GroupKey     string `json:"group_key,omitempty"`
	SeasonIndex  int    `json:"season_index"`
	CreatedAt    time.Time `json:"created_at,omitempty"`
}

func (s *Server) handleSeriesDetail(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	id := r.PathValue("id")
	val, err := s.cache.GetOrLoad(ctx, "series:"+id, 5*time.Minute, false, func(ctx context.Context) (any, error) {
		client := s.getClient()
		batch, err := client.GetSeriesBatch(ctx, []string{id})
		var series *model.Series
		var episodes []model.Episode
		if err == nil && len(batch) > 0 && batch[0].Series != nil {
			series = batch[0].Series
			episodes = batch[0].Episodes
		} else {
			series, err = client.GetSeries(ctx, id)
			if err != nil {
				return nil, err
			}
			epPage, epErr := client.ListEpisodes(ctx, id, sdk.EpisodeOptions{})
			if epErr == nil && epPage != nil {
				episodes = epPage.Items
			}
		}
		epDTOs := make([]episodeDTO, len(episodes))
		for i, ep := range episodes {
			epDTOs[i] = episodeDTO{
				Episode:         ep,
				DurationSeconds: int(ep.Duration.Seconds()),
			}
		}
		return map[string]any{
			"series":   series,
			"episodes": epDTOs,
		}, nil
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, val)
}

func (s *Server) handleSeasons(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	id := r.PathValue("id")
	val, err := s.cache.GetOrLoad(ctx, "seasons:"+id, 10*time.Minute, false, func(ctx context.Context) (any, error) {
		album, err := s.getClient().Seasons(ctx, id)
		if err != nil || album == nil {
			return album, err
		}
		// 回填详情取评分/热度，口径与推荐区一致：优先详情评分行，无则热度格式化。
		ids := make([]string, 0, len(album.Seasons))
		for _, sn := range album.Seasons {
			if sn.SeriesID != "" {
				ids = append(ids, sn.SeriesID)
			}
		}
		byID := map[string]model.Series{}
		if len(ids) > 0 {
			if details, err := s.getClient().GetSeriesBatch(ctx, ids); err == nil {
				for _, d := range details {
					if d.Series != nil && d.Series.ID != "" {
						byID[d.Series.ID] = *d.Series
					}
				}
			}
		}
		out := albumDTO{Album: *album}
		out.Seasons = make([]seasonDTO, 0, len(album.Seasons))
		for _, sn := range album.Seasons {
			dto := seasonDTO{Season: sn}
			if det, ok := byID[sn.SeriesID]; ok {
				dto.Score = scoreFromSeries(det)
				dto.FormatLabel = formatLabel(det)
				dto.CreatedAt = det.CreatedAt
			}
			out.Seasons = append(out.Seasons, dto)
		}
		// 最新一季置顶：按季序号降序；序号缺失(0)或相同的保持上游原序。
		sort.SliceStable(out.Seasons, func(i, j int) bool {
			return out.Seasons[i].Index > out.Seasons[j].Index
		})
		return out, nil
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, val)
}

func (s *Server) handleSeriesRecommend(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	id := r.PathValue("id")
	val, err := s.cache.GetOrLoad(ctx, "recommend:"+id, 10*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.resolveComicRecommend(ctx, id)
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	rec := val.(*recommendDTO)
	covers := make([]model.SeriesSummary, len(rec.Items))
	for i, it := range rec.Items {
		covers[i] = it.SeriesSummary
	}
	s.prefetchSummaryCovers(covers)
	writeJSON(w, http.StatusOK, rec)
}

// 漫剧推荐：最多展示条数，与 MyDouyin 的 MaxComicRecCount 对齐。
const maxComicRecCount = 12

// comicDiscoverChannel 是兜底补足漫剧候选的发现频道名。
const comicDiscoverChannel = "漫剧"

// comicRecPriority 标记候选来源，决定回填后保留条目的先后顺序。
type comicRecCandidate struct {
	item model.SeriesSummary
	prio int
}

// resolveComicRecommend 聚合同类型漫剧推荐（对齐 MyDouyin resolveComicRecs）：
// 同类漫剧搜索 → 通用推荐里的漫剧 → 漫剧频道兜底；回填详情后只保留漫剧。
func (s *Server) resolveComicRecommend(ctx context.Context, seriesID string) (*recommendDTO, error) {
	client := s.getClient()

	// 先取当前剧详情作为同类检索词来源，避免与候选抓取并发读写 current。
	current, _ := client.GetSeries(ctx, seriesID)
	query := comicGenreKeyword(current)

	var (
		recommends    []model.SeriesSummary
		searchHits    []model.SeriesSummary
		discoverItems []model.SeriesSummary
		wg            sync.WaitGroup
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		if rec, err := client.SeriesRecommend(ctx, seriesID); err == nil && rec != nil {
			recommends = rec.Items
		}
	}()
	go func() {
		defer wg.Done()
		if query == "" {
			return
		}
		if page, err := client.Search(ctx, query, sdk.SearchOptions{
			Filters: []string{sdk.SearchFilterComic},
		}); err == nil && page != nil {
			searchHits = page.Items
		}
	}()
	go func() {
		defer wg.Done()
		if page, err := client.Discover(ctx, sdk.DiscoverOptions{Channel: comicDiscoverChannel}); err == nil && page != nil {
			discoverItems = page.Items
		}
	}()
	wg.Wait()

	// 按优先级合并、去重、排除当前剧自身。prio 0/2 来自上游已分类的漫剧
	// 频道（类型搜索、漫剧 Discover），prio 1 是通用推荐需回填判型。
	ordered := make([]comicRecCandidate, 0, len(searchHits)+len(recommends)+len(discoverItems))
	seen := map[string]bool{}
	add := func(item model.SeriesSummary, prio int) {
		if item.ID == "" || item.ID == seriesID || seen[item.ID] {
			return
		}
		seen[item.ID] = true
		ordered = append(ordered, comicRecCandidate{item: item, prio: prio})
	}
	for _, it := range searchHits {
		add(it, 0)
	}
	for _, it := range recommends {
		add(it, 1)
	}
	for _, it := range discoverItems {
		add(it, 2)
	}

	out := make([]summaryDTO, 0, maxComicRecCount)
	if len(ordered) == 0 {
		return &recommendDTO{Items: out}, nil
	}

	// 回填详情以补全标题/封面/集数/分类，并供通用推荐这一路判型；
	// 列表 Summary 不下发类型字段。回填失败不丢条目，退回上游已分类结果。
	ids := make([]string, 0, len(ordered))
	for _, c := range ordered {
		ids = append(ids, c.item.ID)
	}
	byID := map[string]model.Series{}
	if details, err := client.GetSeriesBatch(ctx, ids); err == nil {
		for _, d := range details {
			if d.Series != nil && d.Series.ID != "" {
				byID[d.Series.ID] = *d.Series
			}
		}
	}

	for _, c := range ordered {
		if len(out) >= maxComicRecCount {
			break
		}
		det, ok := byID[c.item.ID]
		// 仅通用推荐这一路需要回填判型；其余两路信任上游漫剧分类。
		if c.prio == 1 && ok && !isMotionComic(det) {
			continue
		}
		dto := summaryDTO{SeriesSummary: c.item}
		if ok {
			if det.Title != "" {
				dto.Title = det.Title
			}
			if det.CoverURL != "" {
				dto.CoverURL = det.CoverURL
			}
			if det.EpisodeCount > 0 {
				dto.EpisodeCount = det.EpisodeCount
			}
			if det.Category != "" {
				dto.Category = det.Category
			}
			dto.Score = scoreFromSeries(det)
		}
		out = append(out, dto)
	}
	return &recommendDTO{Items: out}, nil
}

// 同栏目最终展示兜底上限，防止上游异常回灌过量条目。
const maxAdaptationResults = 48

var (
	adaptBracketTagRe  = regexp.MustCompile(`[\(（\[【][^\)）\]】]{1,20}[\)）\]】]`)
	adaptSeasonTailRe  = regexp.MustCompile(`(?s)\s*(第\s*[0-9一二三四五六七八九十百]+\s*[季部期]|[0-9]+)\s*$`)
	adaptVersionTailRe = regexp.MustCompile(`\s*(短剧版|漫剧版|动态漫版|动漫版|真人版|新版|旧版|完整版|精编版|特别篇|番外篇?)\s*$`)
)

// adaptCoreTitle 剥书名号/括号版本标签/尾部季序与版本尾标，得到同一作品的可比较核心标题。
func adaptCoreTitle(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	for {
		prev := t
		t = strings.TrimSpace(adaptBracketTagRe.ReplaceAllString(t, ""))
		if loc := adaptSeasonTailRe.FindStringIndex(t); loc != nil && loc[0] > 0 {
			t = strings.TrimSpace(t[:loc[0]])
		}
		if loc := adaptVersionTailRe.FindStringIndex(t); loc != nil && loc[0] > 0 {
			t = strings.TrimSpace(t[:loc[0]])
		}
		t = strings.Trim(t, "《》\"'“”‘’-:：·— ")
		if t == prev {
			break
		}
	}
	return t
}

// adaptNormTitleKey 归一化核心标题为小写字母数字串，供跨版本标题比对。
func adaptNormTitleKey(raw string) string {
	core := adaptCoreTitle(raw)
	var b strings.Builder
	for _, r := range core {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// adaptSameWorkMatch 判断候选标题是否命中任一归一化标题键：精确相等，
// 或归一化后双向包含（两侧均不少于 3 个字符，对齐 MyDouyin SameWorkMatch）。
func adaptSameWorkMatch(cand string, keys []string) bool {
	ck := adaptNormTitleKey(cand)
	if ck == "" {
		return false
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if ck == k {
			return true
		}
		if len([]rune(ck)) >= 3 && len([]rune(k)) >= 3 &&
			(strings.Contains(ck, k) || strings.Contains(k, ck)) {
			return true
		}
	}
	return false
}

// adaptCoreWords 从标题提取可用于补充搜索的短核心词：按标点切段，再加前缀片段，
// 去重去空。完整剧名/小说名召回有限时，短词能捞回标题改写幅度较大的同原著变体。
func adaptCoreWords(title string) []string {
	base := adaptCoreTitle(title)
	if base == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(w string) {
		w = strings.TrimSpace(w)
		if r := []rune(w); len(r) >= 2 && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for _, seg := range strings.FieldsFunc(base, func(r rune) bool {
		switch r {
		case '，', ',', '：', ':', '、', '·', ' ', '-', '—', '！', '？':
			return true
		}
		return false
	}) {
		add(seg)
	}
	if r := []rune(base); len(r) >= 4 {
		add(string(r[:4]))
	}
	return out
}

// adaptationsDTO 是「同原著不同版」栏目返回体。
type adaptationsDTO struct {
	Items []adaptationDTO `json:"items"`
}

// resolveAdaptations 聚合同一原著的其他改编版本（对齐 MyDouyin Adaptations 中非本系列季部分）：
// 按原著短标题/小说名/剧名核心词搜索 → 回填详情 → 按原著 bookID（或标题归一化）判定同原著；
// 排除当前剧与本系列多季。排序先漫剧后真人短剧，类型内按核心标题聚拢。
func (s *Server) resolveAdaptations(ctx context.Context, seriesID string) (*adaptationsDTO, error) {
	out := &adaptationsDTO{Items: []adaptationDTO{}}
	client := s.getClient()
	current, err := client.GetSeries(ctx, seriesID)
	if err != nil || current == nil {
		return out, nil
	}

	currentBookID := strings.TrimSpace(current.RelatedNovelBookID)
	if current.Novel != nil && currentBookID == "" {
		currentBookID = strings.TrimSpace(current.Novel.BookID)
	}
	currentAlbum := strings.TrimSpace(current.RelatedAlbumID)

	var titleKeys []string
	addKey := func(t string) {
		if k := adaptNormTitleKey(t); k != "" {
			exists := false
			for _, x := range titleKeys {
				if x == k {
					exists = true
					break
				}
			}
			if !exists {
				titleKeys = append(titleKeys, k)
			}
		}
	}
	if current.Novel != nil {
		addKey(current.Novel.ShortTitle)
		addKey(current.Novel.Title)
	}
	addKey(current.Title)

	// 搜索词：原著短标题 → 小说名 → 剧名核心词，去重。
	var queries []string
	seenQ := map[string]bool{}
	addQuery := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" || seenQ[q] {
			return
		}
		seenQ[q] = true
		queries = append(queries, q)
	}
	if current.Novel != nil {
		addQuery(current.Novel.Title)
		addQuery(current.Novel.ShortTitle)
		for _, w := range adaptCoreWords(current.Novel.ShortTitle) {
			addQuery(w)
		}
	}
	addQuery(current.Title)
	for _, w := range adaptCoreWords(current.Title) {
		addQuery(w)
	}

	// 串行搜索（匿名设备并发易被限流）；小说名最准优先，剧名核心词兜底。
	// 每个关键词再翻一页兜底，避免同原著变体排在第一页之外。
	var searchHits []model.SeriesSummary
	seenHit := map[string]bool{}
	for _, q := range queries {
		cursor := ""
		for page := 0; page < 2; page++ {
			p, err := client.Search(ctx, q, sdk.SearchOptions{PageSize: 30, Cursor: cursor})
			if err != nil || p == nil {
				break
			}
			for _, it := range p.Items {
				if !seenHit[it.ID] {
					seenHit[it.ID] = true
					searchHits = append(searchHits, it)
				}
			}
			if !p.HasMore || p.Cursor == "" {
				break
			}
			cursor = p.Cursor
		}
	}

	// 去重候选，排除当前剧。
	seen := map[string]bool{}
	cands := make([]model.SeriesSummary, 0, len(searchHits))
	officialSet := map[string]bool{}
	addID := func(id string, base model.SeriesSummary) {
		if id == "" || id == seriesID || seen[id] {
			return
		}
		seen[id] = true
		cands = append(cands, base)
	}
	// SameIP：上游 plan 系列剧行直接标注的同一原著改编作品，优先级最高。
	// 上游已认定同原著，回填后不再按标题/bookID 二次过滤（对齐 MyDouyin official 口径）；
	// 其中可能含当前剧与本系列季，后续回填后按专辑/下架/小说卡规则过滤。
	if sameIP, err := client.SameIP(ctx, seriesID); err == nil {
		for _, id := range sameIP {
			addID(id, model.SeriesSummary{ID: id})
			officialSet[id] = true
		}
	}
	// 搜索命中全量收集，回填后再由 bookID/标题/专辑/下架规则过滤；
	// 同 bookID 为强信号，bookID 不同且标题不命中的他剧会在过滤环节被挡。
	// 最终展示条数由 maxAdaptationResults 兜底。
	for _, it := range searchHits {
		addID(it.ID, it)
	}

	byID := map[string]model.Series{}
	hydrate := func(idList []string) {
		if len(idList) == 0 {
			return
		}
		if details, err := client.GetSeriesBatch(ctx, idList); err == nil {
			for _, d := range details {
				if d.Series != nil && d.Series.ID != "" {
					byID[d.Series.ID] = *d.Series
				}
			}
		}
	}
	firstIDs := make([]string, 0, len(cands))
	for _, c := range cands {
		firstIDs = append(firstIDs, c.ID)
	}
	hydrate(firstIDs)

	// 同原著判定：上游 SameIP 标注的候选直接信任；其余 bookID 相同优先，退回标题归一化命中。
	match := func(det model.Series) bool {
		if officialSet[det.ID] {
			return true
		}
		candBook := strings.TrimSpace(det.RelatedNovelBookID)
		if det.Novel != nil && candBook == "" {
			candBook = strings.TrimSpace(det.Novel.BookID)
		}
		if currentBookID != "" && candBook != "" && candBook == currentBookID {
			return true
		}
		return len(titleKeys) > 0 && adaptSameWorkMatch(det.Title, titleKeys)
	}

	// 第二轮：已命中候选所属的其他专辑，展开同专辑各季，补全跨专辑多季变体。
	albumSeen := map[string]bool{}
	for _, c := range cands {
		det, ok := byID[c.ID]
		if !ok {
			continue
		}
		album := strings.TrimSpace(det.RelatedAlbumID)
		if album == "" || album == currentAlbum || albumSeen[album] {
			continue
		}
		if !match(det) {
			continue
		}
		albumSeen[album] = true
		if albumDetail, err := client.Seasons(ctx, c.ID); err == nil && albumDetail != nil {
			for _, sn := range albumDetail.Seasons {
				if sn.SeriesID == "" || seen[sn.SeriesID] {
					continue
				}
				seen[sn.SeriesID] = true
				cands = append(cands, model.SeriesSummary{
					ID:           sn.SeriesID,
					Title:        sn.Title,
					CoverURL:     sn.CoverURL,
					EpisodeCount: sn.EpisodeCount,
				})
			}
		}
	}
	secondIDs := make([]string, 0, len(cands))
	for _, c := range cands {
		if _, ok := byID[c.ID]; !ok {
			secondIDs = append(secondIDs, c.ID)
		}
	}
	hydrate(secondIDs)

	added := map[string]bool{}
	for _, it := range cands {
		if len(out.Items) >= maxAdaptationResults {
			break
		}
		if added[it.ID] {
			continue
		}
		det, ok := byID[it.ID]
		if !ok || strings.TrimSpace(det.Title) == "" {
			continue
		}
		// 回填后 ID 仍等于原著 bookID 的是上游小说卡混入搜索结果，不是剧集，排除避免死链。
		if strings.TrimSpace(det.ID) == "" || (currentBookID != "" && strings.TrimSpace(det.ID) == currentBookID) {
			continue
		}
		// 本系列多季归「全系列季」栏目，这里排除。
		if currentAlbum != "" && strings.TrimSpace(det.RelatedAlbumID) == currentAlbum {
			continue
		}

		if !match(det) {
			continue
		}

		dto := adaptationDTO{ID: it.ID, Title: it.Title, CoverURL: it.CoverURL, EpisodeCount: it.EpisodeCount}
		if det.Title != "" {
			dto.Title = det.Title
		}
		if det.CoverURL != "" {
			dto.CoverURL = det.CoverURL
		}
		if det.EpisodeCount > 0 {
			dto.EpisodeCount = det.EpisodeCount
		}
		dto.Score = scoreFromSeries(det)
		dto.Format = formatLabel(det)
		dto.CreatedAt = det.CreatedAt
		// 上游未下发季序号（零值）记 -1，solo 多属此情况；固定下发不省略。
		dto.SeasonIndex = det.SeasonIndex
		if dto.SeasonIndex <= 0 {
			dto.SeasonIndex = -1
		}
		// 归组键：同一专辑各季用 album:<专辑id>；无专辑的单部各自成 solo，用 item:<条目id>，
		// 每条都带组键，前端不再靠空串回落自身 id。
		if album := strings.TrimSpace(det.RelatedAlbumID); album != "" {
			dto.GroupKey = "album:" + album
		} else {
			dto.GroupKey = "item:" + dto.ID
		}
		added[it.ID] = true
		out.Items = append(out.Items, dto)
	}

	// 排序：漫剧在前、真人短剧在后；同类型内复合组（多季）整体在前、solo 单部垫底。
	// 复合组之间按组级代表发布时间（组内季序最大那条）最新在前；solo 之间按自身发布时间最新在前。
	// 同组内按季序降序；时间平手/都缺失保持组键字典序，再平手稳定原序（SliceStable）。
	groupCount := map[string]int{}
	for _, it := range out.Items {
		groupCount[it.GroupKey]++
	}
	// 组级代表时间：组内季序最大那条的发布时间，与折叠态标题行口径一致。
	groupRepTime := map[string]time.Time{}
	groupRepIdx := map[string]int{}
	for _, it := range out.Items {
		if cur, ok := groupRepIdx[it.GroupKey]; !ok || it.SeasonIndex > cur {
			groupRepTime[it.GroupKey] = it.CreatedAt
			groupRepIdx[it.GroupKey] = it.SeasonIndex
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		comicA, comicB := isMotionComic(byID[a.ID]), isMotionComic(byID[b.ID])
		if comicA != comicB {
			return comicA
		}
		ka, kb := a.GroupKey, b.GroupKey
		multiA, multiB := groupCount[ka] > 1, groupCount[kb] > 1
		if multiA != multiB {
			return multiA
		}
		if ka != kb {
			ta, tb := groupRepTime[ka], groupRepTime[kb]
			switch {
			case ta.IsZero() && tb.IsZero():
				return ka < kb
			case ta.IsZero():
				return false
			case tb.IsZero():
				return true
			case !ta.Equal(tb):
				return ta.After(tb)
			}
			return ka < kb
		}
		sa, sb := a.SeasonIndex, b.SeasonIndex
		if sa != sb {
			return sa > sb
		}
		return false
	})

	// 每条保留自身的发布时间；折叠态组标题行的组级时间由前端取置顶最新季（items[0]）自身时间。

	covers := make([]model.SeriesSummary, len(out.Items))
	for i, a := range out.Items {
		covers[i] = model.SeriesSummary{ID: a.ID, Title: a.Title, CoverURL: a.CoverURL}
	}
	s.prefetchSummaryCovers(covers)
	return out, nil
}

func (s *Server) handleAdaptations(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	id := r.PathValue("id")
	val, err := s.cache.GetOrLoad(ctx, "adaptations:"+id, 10*time.Minute, false, func(ctx context.Context) (any, error) {
		return s.resolveAdaptations(ctx, id)
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, val)
}

// scoreFromSeries 优先取详情评分行（如「9.2分」）；无评分行时按热度分格式化兜底，
// 口径对齐 MyDouyin：评分行空且 Heat>0 才用热度，Heat<=0 留空。
func scoreFromSeries(s model.Series) string {
	for _, row := range s.Rows {
		if row.Kind == model.InfoScore {
			if t := strings.TrimSpace(row.Text); t != "" {
				return t
			}
		}
	}
	return formatHeat(s.Heat)
}

// formatLabel 给出卡片右上角的作品格式标签（对齐 MyDouyin AdaptationFormatLabel）：
// 漫剧（动态漫）标「漫剧」，其余标「真人短剧」。
func formatLabel(s model.Series) string {
	if isMotionComic(s) {
		return "漫剧"
	}
	return "真人短剧"
}

// formatHeat 热度文案：>=10000 折万保留一位小数，否则原样；<=0 返回空串。
func formatHeat(heat int64) string {
	if heat <= 0 {
		return ""
	}
	if heat >= 10000 {
		return fmt.Sprintf("%.1f万热度", float64(heat)/10000)
	}
	return fmt.Sprintf("%d热度", heat)
}

// comicGenreKeyword 取当前剧首个题材分类标签作为同类漫剧检索词；无可用标签时返回空串。
func comicGenreKeyword(series *model.Series) string {
	if series == nil {
		return ""
	}
	for _, row := range series.Rows {
		if row.Kind != model.InfoCategory {
			continue
		}
		if t := strings.TrimSpace(row.Text); t != "" && !hasComicKeyword(t) {
			return t
		}
	}
	return ""
}

// hasComicKeyword 判断文本是否含漫剧/动态漫类关键词（对齐 MyDouyin HasComicKeyword）。
func hasComicKeyword(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	for _, kw := range []string{"漫剧", "动态漫", "动漫", "动画", "ai剧", "ai漫"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// isMotionComic 依据回填详情判断是否为漫剧；类型未知时退回标题/分类/标签关键词兜底。
func isMotionComic(s model.Series) bool {
	if s.ContentType == model.ContentMotionComic {
		return true
	}
	if hasComicKeyword(s.Title) || hasComicKeyword(s.Category) {
		return true
	}
	for _, row := range s.Rows {
		if hasComicKeyword(row.Text) {
			return true
		}
	}
	return false
}

func (s *Server) handleDanmaku(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seriesID := r.PathValue("seriesId")
	episodeID := r.PathValue("episodeId")
	q := r.URL.Query()
	client := s.getClient()

	// By default fetch all pages of an episode (capped at 12 pages) so the web player
	// can render synchronized danmaku smoothly across seeks.
	if q.Get("all") == "1" || (q.Get("cursor") == "" && q.Get("start_ms") == "") {
		var all []model.Danmaku
		seen := make(map[string]struct{})
		var total int64
		cursor := ""
		for i := 0; i < 12; i++ {
			page, err := client.ListDanmaku(ctx, seriesID, episodeID, sdk.DanmakuOptions{
				Cursor:   cursor,
				PageSize: 90,
			})
			if err != nil {
				if len(all) > 0 {
					break
				}
				writeSDKError(w, err)
				return
			}
			if page.Total > total {
				total = page.Total
			}
			for _, dm := range page.Items {
				if dm.ID != "" {
					if _, dup := seen[dm.ID]; dup {
						continue
					}
					seen[dm.ID] = struct{}{}
				}
				all = append(all, dm)
			}
			if !page.HasMore || page.Cursor == "" {
				break
			}
			cursor = page.Cursor
		}
		if all == nil {
			all = []model.Danmaku{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": all,
			"total": total,
		})
		return
	}

	var startMs int64
	if raw := q.Get("start_ms"); raw != "" {
		startMs, _ = strconv.ParseInt(raw, 10, 64)
	}
	page, err := client.ListDanmaku(ctx, seriesID, episodeID, sdk.DanmakuOptions{
		Cursor:  q.Get("cursor"),
		StartMs: startMs,
	})
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleEpisodeComments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seriesID := r.PathValue("seriesId")
	episodeID := r.PathValue("episodeId")
	page, err := s.comments.ListEpisodeComments(ctx, seriesID, episodeID, r.URL.Query().Get("cursor"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleSeriesComments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seriesID := r.PathValue("seriesId")
	page, err := s.comments.ListSeriesComments(ctx, seriesID, r.URL.Query().Get("cursor"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleEpisodeCommentReplies(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seriesID := r.PathValue("seriesId")
	episodeID := r.PathValue("episodeId")
	commentID := r.PathValue("commentId")
	page, err := s.comments.ListEpisodeReplies(ctx, seriesID, episodeID, commentID, r.URL.Query().Get("cursor"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleSeriesCommentReplies(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	seriesID := r.PathValue("seriesId")
	commentID := r.PathValue("commentId")
	page, err := s.comments.ListSeriesReplies(ctx, seriesID, commentID, r.URL.Query().Get("cursor"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	person, err := s.getClient().Person(ctx, r.PathValue("id"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, person)
}

func (s *Server) handlePersonWorks(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	works, err := s.getClient().PersonWorks(ctx, r.PathValue("id"), r.URL.Query().Get("cursor"))
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, works)
}

func (s *Server) handleResolvePlayback(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	id := r.PathValue("id")
	force := r.URL.Query().Get("refresh") == "1"
	series := r.URL.Query().Get("series")
	info, err := s.media.Resolve(ctx, s.getClient(), id, series, force)
	if err != nil {
		writeSDKError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	s.media.ServeStream(w, r, r.PathValue("token"))
}

func (s *Server) handleVMP4Play(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVMP4Play(w, r, r.PathValue("token"))
}

func (s *Server) handleVMP4Download(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVMP4Download(w, r, r.PathValue("token"))
}

func (s *Server) handleVFFPlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVFFPlay(w, r, r.PathValue("token"))
}

// handleVffgoOpen 建立 vffgo 会话：按 token 查主表 entry 快照，开独立随机端口子 mux，
// 返回媒体绝对地址与会话 token。外壳与内核都在 media 子包，本 handler 只做转发。
// 与 Wails binding OpenSession 为并列出口。
func (s *Server) handleVffgoOpen(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	mediaURL, sessionToken, err := s.media.OpenVffGoSession(ctx, token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "VFFGO_OPEN_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token":     sessionToken,
		"media_url": mediaURL,
	})
}

// handleVffgoClose 释放 vffgo 会话：关闭 listener 并摘除句柄；内核会话与缓存不清。
func (s *Server) handleVffgoClose(w http.ResponseWriter, r *http.Request) {
	s.media.CloseVffGoSession(r.PathValue("token"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleVffMseInit(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseInit(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMsePlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMsePlay(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualInit(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualInit(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualPlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualPlay(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseSingleGlobalInit(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseSingleGlobalInit(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseSingleGlobalPlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseSingleGlobalPlay(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualGlobalInit(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualGlobalInit(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualGlobalPlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualGlobalPlay(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualGlobalGoInit(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualGlobalGoInit(w, r, r.PathValue("token"))
}

func (s *Server) handleVffMseDualGlobalGoPlay(w http.ResponseWriter, r *http.Request) {
	s.media.ServeVffMseDualGlobalGoPlay(w, r, r.PathValue("token"))
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

func writeSDKError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sdk.ErrContentUnavailable):
		writeError(w, http.StatusNotFound, "CONTENT_UNAVAILABLE", "内容已下架、不存在或暂无数据")
	case errors.Is(err, sdk.ErrAnonymousLimited):
		writeError(w, http.StatusTooManyRequests, "ANONYMOUS_LIMITED", "匿名设备暂时受限，可稍后重试或在设置中重置匿名设备")
	case errors.Is(err, sdk.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "请求过于频繁，请稍后再试")
	case errors.Is(err, sdk.ErrAuthenticationRequired):
		writeError(w, http.StatusForbidden, "AUTHENTICATION_REQUIRED", "该内容需要登录，匿名模式无法访问")
	case errors.Is(err, sdk.ErrSignerUnavailable):
		writeError(w, http.StatusServiceUnavailable, "SIGNER_UNAVAILABLE", "签名服务不可用："+err.Error())
	case errors.Is(err, sdk.ErrSignatureRejected):
		writeError(w, http.StatusBadGateway, "SIGNATURE_REJECTED", "服务端拒绝了请求签名，建议切换外置签名服务")
	case errors.Is(err, sdk.ErrDeviceRejected):
		writeError(w, http.StatusServiceUnavailable, "DEVICE_REJECTED", "匿名设备被拒，请重置匿名设备后重试")
	case errors.Is(err, sdk.ErrChallengeRequired):
		writeError(w, http.StatusForbidden, "CHALLENGE_REQUIRED", "触发安全验证，匿名模式暂无法继续")
	case errors.Is(err, sdk.ErrParamInvalid), errors.Is(err, sdk.ErrInvalidOptions):
		writeError(w, http.StatusBadRequest, "PARAM_INVALID", err.Error())
	case errors.Is(err, sdk.ErrTransport):
		writeError(w, http.StatusBadGateway, "TRANSPORT", "上游网络请求失败，请检查服务器网络")
	default:
		writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
	}
}
