// hong-guo-player-com.phoenix.read 是基于 Wails3 框架的红果短剧第三方桌面播放器。
//
// 后端协议层（目录 / 搜索 / 详情 / 播放 / 弹幕 / 排行榜 / 媒体与图片代理）与
// 前端 Vue3 界面、播放器均迁移自 openhongguo-web；
// Wails3 桌面壳（内嵌前端产物、主窗口、同源 HTTP 服务）参照 HGplayer 的接法。
//
// 本文件是应用入口：解析数据目录，组装媒体服务与 API 服务，
// 把同源 HTTP 处理器挂到 Wails AssetServer（/api 由后端处理，其余交给前端静态资源），
// 创建主窗口并运行应用。
package main

import (
	"embed"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/api"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/apppath"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Wails 使用 Go 的 embed 把前端产物嵌入二进制。
// frontend/dist 下的所有文件都会被嵌入并由 AssetServer 提供。
//
//go:embed all:frontend/dist
var frontendAssets embed.FS

// app 聚合应用运行期依赖，供同源 HTTP 处理器与各服务使用。
type app struct {
	dirs           apppath.Dirs
	logger         *log.Logger
	apiSrv         *api.Server
	mediaSvc       *media.Service
	vffGoBinding   *vffGoBinding
	webviewDataDir string
}

func main() {
	a, err := newApp()
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}

	handler := a.assetHandler()

	// 除桌面窗口外，再开放一个同源 HTTP 服务，便于用系统浏览器（含局域网内
	// 其它设备）访问同一套前端与 /api 后端。默认监听 127.0.0.1:7788；
	// 可用 HGPP_WEB_ADDR 覆盖（如需监听所有网卡设为 0.0.0.0:7788），
	// 设为 "-" 则关闭该浏览器访问服务。
	webAddr := envOr("HGPP_WEB_ADDR", "0.0.0.0:7788")
	if webAddr != "-" {
		go serveHTTP(webAddr, handler)
	}

	w := application.New(application.Options{
		Name:        "hong-guo-player",
		Description: "红果短剧第三方播放器（Wails3）",
		Services: []application.Service{
			application.NewService(a.vffGoBinding),
		},
		Assets: application.AssetOptions{
			// 同源路由：/api 由后端服务处理，其余路径交由前端静态资源（含 SPA 历史回退）。
			Handler: handler,
		},
		Windows: application.WindowsOptions{
			AdditionalBrowserArgs: debugBrowserArgs(),
			WebviewUserDataPath:   a.webviewDataDir,
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	// 主窗口：加载同源根路径。
	w.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "红果短剧",
		Width:            1280,
		Height:           800,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(17, 19, 24),
		URL:              "/",
		// release 构建（-tags production）下关闭 WebView2 默认右键菜单；
		// dev 构建 isDebugMode=true，框架会强制保留右键便于调试。
		DefaultContextMenuDisabled: true,
	})

	if err := w.Run(); err != nil {
		log.Fatal(err)
	}
}

// newApp 初始化数据目录、媒体服务与 API 服务。
func newApp() (*app, error) {
	dirs, err := apppath.Resolve()
	if err != nil {
		return nil, err
	}
	if err := dirs.Ensure(); err != nil {
		return nil, err
	}

	// WebView2 用户数据目录（localStorage / 网站缓存等），统一放在应用数据根目录下，
	// 避免落到默认的 %APPDATA%\<exe名> 目录。WebView2 会在该目录内自建 EBWebView。
	webviewDataDir := filepath.Join(dirs.Base, "frontend")
	if err := os.MkdirAll(webviewDataDir, 0o755); err != nil {
		return nil, err
	}

	logger := log.New(os.Stdout, "[hong-guo-player] ", log.LstdFlags)

	mediaSvc, err := media.NewService(media.Config{
		CacheDir:         filepath.Join(dirs.Data, "media-cache"),
		MaxCacheMB:       envInt64("HGPP_CACHE_MAX_MB", 512),
		FFmpegPath:       envOr("HGPP_FFMPEG_PATH", ""),
		Logger:           logger,
	})
	if err != nil {
		return nil, err
	}

	// 裸 TCP 媒体基址：生产窗口内 <video> 走 Wails 自定义 scheme 桥接会挂起，
	// 下发裸 127.0.0.1 端口让前端把媒体源直连本地 HTTP 服务；关闭浏览器访问服务时留空。
	mediaBase := mediaBaseFromAddr(envOr("HGPP_WEB_ADDR", "0.0.0.0:7788"))

	apiSrv, err := api.NewServer(api.Config{
		ProfilePath:  filepath.Join(dirs.Data, "anonymous.json"),
		SettingsPath: filepath.Join(dirs.Data, "settings.json"),
		SignerURL:    envOr("HGPP_SIGNER_URL", ""),
		SignerToken:  envOr("HGPP_SIGNER_TOKEN", ""),
		DeviceResets: int(envInt64("HGPP_DEVICE_RESETS", 3)),
		MediaBase:    mediaBase,
		Media:        mediaSvc,
		Logger:       logger,
	})
	if err != nil {
		return nil, err
	}
	// 启动后异步预热默认频道与榜单，首屏访问更接近瞬时。
	apiSrv.Warmup()

	return &app{
		dirs:           dirs,
		logger:         logger,
		apiSrv:         apiSrv,
		mediaSvc:       mediaSvc,
		vffGoBinding:   &vffGoBinding{mediaSvc: mediaSvc},
		webviewDataDir: webviewDataDir,
	}, nil
}

// assetHandler 组装前端静态资源 + 同源 /api 的 Handler。
func (a *app) assetHandler() http.Handler {
	// 框架文件服务器：生产构建从 embed FS 提供前端产物；
	// dev 构建（wails3 dev 注入 FRONTEND_DEVSERVER_URL）自动反向代理到 Vite，接通 HMR。
	static := application.AssetFileServerFS(frontendAssets)

	spa := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 未匹配到具体 /api 路由的请求兜底 404，不落入前端静态处理。
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})

	mux := http.NewServeMux()
	a.apiSrv.RegisterRoutes(mux)
	// 未匹配 /api 的路径交回前端静态处理器。
	mux.Handle("/", spa)
	// CORS 包在最外层：生产窗口内 fetch（含下载接口）从 wails.localhost 直连裸 TCP
	// 127.0.0.1:7788 属跨源；scheme 同源访问不带 Origin，不受影响。
	return withCORS(withLogging(mux, a.logger))
}

// serveHTTP 以标准 HTTP 服务承载与桌面窗口相同的同源 handler，
// 使前端也能用系统浏览器（含局域网内其它设备）访问；/api 复用同一后端代码。
func serveHTTP(addr string, handler http.Handler) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("浏览器访问服务启动失败（%s）: %v", addr, err)
		return
	}
	log.Printf("浏览器访问: http://%s", ln.Addr())
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Printf("浏览器访问服务退出: %v", err)
	}
}

// withLogging 记录 /api 请求的访问日志，不改动响应体。媒体请求附带请求 Range 与响应
// Content-Range / Content-Length / 缓存来源（X-VMP4-Cache）便于排查按需解密链路。
func withLogging(next http.Handler, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			return
		}
		reqURL := r.URL.Path
		if r.URL.RawQuery != "" {
			reqURL += "?" + r.URL.RawQuery
		}
		fields := make([]string, 0, 4)
		if rg := strings.TrimSpace(r.Header.Get("Range")); rg != "" {
			fields = append(fields, "Range: "+rg)
		}
		if cr := w.Header().Get("Content-Range"); cr != "" {
			fields = append(fields, "Content-Range: "+cr)
		}
		if cl := w.Header().Get("Content-Length"); cl != "" {
			fields = append(fields, "Content-Length: "+cl)
		}
		if xc := w.Header().Get("X-VMP4-Cache"); xc != "" {
			fields = append(fields, "X-VMP4-Cache: "+xc)
		}
		line := r.Method + " " + reqURL + " -> " + time.Since(start).Round(time.Millisecond).String()
		if len(fields) > 0 {
			line += " [" + strings.Join(fields, "] [") + "]"
		}
		logger.Println(line)
	})
}

// withCORS 为裸 TCP 跨源访问补跨源响应头。生产 Wails 窗口页面 origin 为
// http://wails.localhost，而媒体/下载 fetch 直连本地 127.0.0.1:7788，浏览器按跨源
// 处理；scheme 同源请求不带 Origin，这里不做任何改动。预检 OPTIONS 直接应答，不下游分发。
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" && corsAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			// 页面从普通来源访问回环私有地址时，Chromium 私有网络访问(PNA)要求该声明。
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
			// 非简单响应头需显式暴露，前端 JS 才能经 headers.get 读取。
			w.Header().Set("Access-Control-Expose-Headers",
				"X-Next-Key-Pts-Sec, X-Next-Key-Pts-Tick, X-Seg-Start-Dts-Sec, X-Video-Bytes, X-Audio-Bytes, X-Video-Start-Dts-Sec, X-Audio-Start-Dts-Sec, X-Duration-Sec, X-VMP4-Cache, Content-Range, Content-Disposition")
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// corsAllowedOrigin 放行嵌入窗口与本地开发/回环来源，其余跨源来源不回显允许头。
func corsAllowedOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "wails.localhost", "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// debugBrowserArgs 在开发模式（wails3 dev 会设置 FRONTEND_DEVSERVER_URL）
// 为 WebView2 打开远程调试端口；也可单独通过 HGPP_DEBUG_PORT 开启，便于对嵌入
// 产物做 CDP 实测；两者都未设置时不带调试端口。
func debugBrowserArgs() []string {
	devURL := os.Getenv("FRONTEND_DEVSERVER_URL")
	dbgPort := os.Getenv("HGPP_DEBUG_PORT")
	if devURL == "" && dbgPort == "" {
		return nil
	}
	if dbgPort == "" {
		dbgPort = "9222"
	}
	return []string{"--remote-debugging-port=" + dbgPort}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// mediaBaseFromAddr 把监听地址转成裸回环媒体基址 http://127.0.0.1:<port>。
// addr 为 "-"（关闭浏览器访问服务）或无法解析时返回空串，前端回退相对路径。
func mediaBaseFromAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" || addr == "-" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = "", addr
	}
	if port == "" {
		port = "7788"
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func envInt64(key string, fallback int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}
