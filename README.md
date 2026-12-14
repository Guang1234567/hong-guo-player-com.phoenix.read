# hong-guo-player-com.phoenix.read

基于 **Wails3** 框架的红果短剧第三方桌面播放器。

- **前端界面 / 播放器 / 后端业务接口**：
  迁移自[meimingqi222/openhongguo-web](https://github.com/meimingqi222/openhongguo-web)。
  技术栈为 Vue3 + Vite + 原生 fetch，完整保留目录、搜索、筛选、榜单、人物、剧集、播放、
  弹幕，以及图片 / 流媒体代理等功能。
- **Wails3 桌面壳接法**：
  参照[`rizxfrog/HGplayer`](https://github.com/rizxfrog/HGplayer)，涵盖内嵌前端产物、主窗口、
  同源 HTTP 服务、数据目录解析与 Windows 打包骨架。
- **协议 SDK**：
  [Guang1234567/openhongguo forked from meimingqi222/openhongguo](https://github.com/Guang1234567/openhongguo)，包含上游社区的兼容性修复；`go.mod` 通过 `replace` 引用。

> 本项目仅用于学习与个人研究，使用请遵守对应平台的用户协议及相关法律法规。

---

## 运行时截图

<table>
  <tr>
    <td width="50%"><img src="./docs/images/程序运行时截图_001.png" alt="程序运行时截图_001" width="100%"></td>
    <td width="50%"><img src="./docs/images/程序运行时截图_002.png" alt="程序运行时截图_002" width="100%"></td>
  </tr>
</table>

## 目录结构

```
hong-guo-player-com.phoenix.read/
├── main.go                     # Wails3 入口：组装服务、挂载同源路由、创建主窗口
├── go.mod / go.sum
├── Taskfile.yml                # wails3/task 任务入口（dev / build / package / run）
├── build/
│   ├── config.yml              # Wails3 信息与 dev 模式配置
│   ├── Taskfile.yml            # 通用构建任务（前端依赖、产物、bindings、图标）
│   └── windows/…               # Windows 打包（syso、NSIS、MSIX、清单）
├── internal/
│   ├── apppath/                # 应用数据目录解析（环境变量 / 用户目录）
│   ├── api/                    # HTTP 业务接口（目录/搜索/详情/播放/弹幕/榜单…）
│   └── media/                  # 流媒体解密 / 分段 / 代理与缓存
│       ├── mp4box/             # 中立 MP4 盒解析模型（vmp4 复用）
│       ├── ffmpeg_binding/      # ffmpeg dll 懒加载 / 符号 / ABI 镜像（vff、vffmse 共用）
│       ├── vmp4/               # 纯 Go CENC-AES-CTR 解密 + 虚拟可寻址渐进 MP4 直喂
│       ├── vff/                # ffmpeg 库内解密 + remux 成 fMP4，原生 <video>.src 直喂
│       └── vffmse/             # ffmpeg 库内 demux，按需按秒 seek 出 fMP4，前端 MSE 消费
├── third_party/openhongguo/    # 协议 SDK（本地 vendored）
├── lib/ffmpeg/                 # vff / vffmse 路线运行期 ffmpeg 9.1.0 共享库 dll（Git LFS 管理）
└── frontend/                   # Vue3 + Vite 前端（迁移自 openhongguo-web）
    ├── src/
    ├── package.json
    ├── vite.config.ts          # 产物输出到 frontend/dist，供 Go embed 内嵌
    └── dist/                   # 前端构建产物（go:embed all:frontend/dist）
```

## 技术栈

- 后端：Go 1.26+、Wails3 (`github.com/wailsapp/wails/v3 v3.0.0`)、标准库 `net/http`
- 前端：Vue 3、Vue Router 4、Vite 6、TypeScript、lucide-vue-next、libheif-js
- 桌面：以 Windows（WebView2）为主；macOS / Linux 打包骨架随 Wails3 模板保留

## 前置要求

- Go **1.26+**（wails/v3 v3.0.0 要求）
- Node.js **20+** 与 npm
- [Wails3 CLI](https://wails.io/)：`wails3 version` 可正常执行
- [Git LFS](https://git-lfs.com/)：仓库内 `lib/ffmpeg/...` 下的 ffmpeg 共享库 dll 由 LFS 管理，克隆前需安装（详见下方「克隆须知」）
- Windows 桌面运行时：WebView2（Win11 自带；旧版本可通过 NSIS 引导包安装）

## 克隆须知（Git LFS）

`lib/ffmpeg/9.1.0/windows-x64/` 下的 ffmpeg 共享库 dll（62 个，约 127MB）由 **Git LFS** 存储，git 仓库里只保存对应的 LFS 指针文本，真实二进制不进普通历史。

- 克隆前请先在本机安装 [Git LFS](https://git-lfs.com/)，并执行一次 `git lfs install` 装好全局钩子。
- 安装完成后正常 `git clone`，LFS 会在检出（smudge）时自动还原出真实 dll，无需额外操作。
- 如果克隆后该目录下的 `*.dll` 打开仍是指针文本（首行为 `version https://git-lfs.github.com/spec/v1`），在仓库根目录执行一次即可拉取真实文件：

  ```bash
  git lfs pull
  ```

- GitHub 等主流远端平台默认支持 LFS 存储；若使用自建 Git 服务，需先在服务端开启 LFS 支持，否则 dll 无法上传 / 还原。

## 快速开始

### 1. 开发模式（推荐，Wails3 热加载）

```bash
# 在项目根目录执行
wails3 task dev
# 等价于：wails3 dev -config ./build/config.yml -port 9245
```

- 前端由 Vite dev server 提供（端口见 `Taskfile.yml` 的 `VITE_PORT`），
  `/api` 由 Go 后端处理；Vite 开发代理指向 `127.0.0.1:8080`。
- 首次运行会自动安装前端依赖并生成 Wails bindings（本项目未暴露绑定方法，bindings 为空）。

### 2. 纯手动构建（不依赖 wails3 CLI 任务）

```bash
# 2.1 构建前端产物到 frontend/dist
cd frontend
npm install
npm run build
cd ..

# 2.2 构建桌面可执行文件（Windows）
go build -o bin/hong-guo-player.exe .
```

> 注意：`//go:embed all:frontend/dist` 要求 `frontend/dist` 目录必须存在。
> 首次裸 `go build` 前请先执行一次前端构建，或保留仓库内的占位 `dist/index.html`。

### 3. 生产打包

```bash
# 构建当前平台可执行文件
wails3 task build

# 打包安装程序（默认 Windows NSIS）
wails3 task package

# 指定安装范围 / 格式
wails3 task package FORMAT=msix
wails3 task package INSTALL_SCOPE=user
```

打包产物位于 `bin/`。修改 `build/config.yml` 中的 `info`（公司、产品、标识、版本）后，
执行 `wails3 task common:update:build-assets` 即可重新生成图标、syso、plist/清单等资产。

## 同源 HTTP 服务（浏览器访问）

除桌面窗口外，应用默认再启动一个同源 HTTP 服务，便于用系统浏览器（含局域网内其它设备）
访问同一套前端与 `/api` 后端：

- 监听地址：`127.0.0.1:8080`
- 覆盖方式：环境变量 `HGPP_WEB_ADDR`（设为 `0.0.0.0:8080` 允许局域网访问；设为 `-` 关闭）

## 环境变量

HGPP = HongGuo Player Phoenix
Hong-Guo          Player        Phoenix
(红果)            (播放器)      (本项目代号)

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `HGPP_DATA_DIR` | 系统用户目录下的应用目录 | 数据根目录（设备档案、设置、媒体缓存、日志） |
| `HGPP_WEB_ADDR` | `127.0.0.1:8080` | 浏览器访问用的同源 HTTP 地址，`-` 关闭 |
| `HGPP_SIGNER_URL` | 空 | 远端签名服务地址（可选） |
| `HGPP_SIGNER_TOKEN` | 空 | 远端签名服务令牌（可选） |
| `HGPP_DEVICE_RESETS` | `3` | 匿名设备身份重置次数 |
| `HGPP_CACHE_MAX_MB` | `512` | 媒体/图片缓存上限（MB） |
| `HGPP_FFMPEG_PATH` | 空 | 本机 FFmpeg 可执行文件路径（可选，用于服务端转封装兜底） |
| `HGPP_DEBUG_PORT` | `9222` | 开发模式 WebView2 远程调试端口 |

## 数据目录

- Windows：`%APPDATA%\hong-guo-player-com.phoenix.read\`
- macOS / Linux：`~/.hong-guo-player-com.phoenix.read/`
- 目录布局：
  - `backend/data/`：匿名设备档案（`anonymous.json`）、设置（`settings.json`）与媒体缓存（`media-cache/`）
  - `backend/logs/`：日志
  - `frontend/`：WebView2 用户数据（`EBWebView`，含 localStorage）
- 数据根目录可通过 `HGPP_DATA_DIR` 覆盖。

## 接口概览（`/api`）

后端在 `internal/api/handler.go` 注册，前端在 `frontend/src/api/client.ts` 调用，主要包括：

- 目录：`GET /api/discover`、`GET /api/new-releases`、`GET /api/rank`
- 搜索：`GET /api/search`、`/api/search/suggest`、`/api/search/hot`、`/api/search/cues`
- 筛选：`GET /api/filter/panel`、`POST /api/filter`
- 剧集：`GET /api/series/{id}`、`/seasons`、`/recommend`、`/episodes/{episodeId}/danmaku`
- 人物：`GET /api/person/{id}`、`/api/person/{id}/works`
- 播放：`GET /api/episodes/{id}/play`、`GET /api/stream/{token}`
- 播放路线：`GET /api/vmp4/play/{token}`、`GET /api/vff/play/{token}`、
  `GET /api/vffmse/{token}/init`、`/play?seek_tick=<刻度>` 或 `/play?seek_pts=<秒>`
- 代理：`GET /api/img`（图片/HEIC）
- 状态与维护：`GET /api/status`、`GET /api/health`、`POST /api/settings/signer`、
  `POST /api/device/reset`、`POST /api/cache/clear`

## 播放路线（三条并行，可切换）

播放器在后端维护三条**同级、并行、可互切**的解码路线；彼此之间不做自动回退、不设看门狗兜底。一条流同时具备多条路线时，前端路线下拉让用户选择。

> 路线隔离：用户选中某条路线后，运行期失败只在该路线内部重试（退避到策略上限），随后就地抛出致命错误并标错，**不会**自动落到另一条路线（如 vffmse 不具备条件时不回退 vff / vmp4 / 直连）。切换到别的路线只能由用户在下拉里显式选择，触发整集重载或引擎热切换。

| 路线 | 后端 | 前端 | 说明 |
| --- | --- | --- | --- |
| `vmp4` | 纯 Go 实现 CENC-AES-CTR 解密，按样本解密后回填成虚拟可寻址渐进 MP4 | 原生 `<video>.src` 直喂，浏览器按字节 Range 取片 | 不依赖 ffmpeg dll |
| `vff` | ffmpeg 库内解密 + 库内 remux 成 fMP4 | 原生 `<video>.src` 直喂 | 依赖 `lib/ffmpeg` dll |
| `vffmse` | ffmpeg 库内 demux（读包 / 解密 / 按需 seek）；喂库入参与续片锚点走呈现轴 PTS（对齐 mpv `demux_seek_lavf` 喂 PTS + BACKWARD）。续片锚点回传边界关键帧 **PTS 原始流刻度**（`seek_tick` 无损喂库，不经秒浮点往返——往返会压低刻度致 BACKWARD 错退上一 GOP）；秒值仅给前端水位比较。分片起点回传 DTS 仅作 MSE `timestampOffset` 对齐；后端在新会话内 seek 到关键帧后按需读出一片 fMP4；**不预切段、不出段清单、不回填**对外可寻址 MP4 | 前端 MSE `appendBuffer` 消费 init 段 + 按需分片 | 依赖 `lib/ffmpeg` dll；决策层参照 mpv |

### vffmse 前端三层（可插拔）

`frontend/src/media/vffmse/` 下按职责分三层，决策可在运行期替换，Engine 与 Transport 不随策略改动：

- **Transport**（`transport.ts`）：只负责按 URL 取字节，init 段与 `play`（`seek_tick` 刻度锚点 / `seek_pts` 秒）通路，独立超时与中止信号；不含任何选片 / 淘汰 / 重试决策。
- **Policy**（`policy.ts` + `mpvPolicy.ts`）：`DemuxPolicy` 接口封装预取下限、后向淘汰窗口、重试次数与退避、EoS 判定。首任实现 `MpvDemuxPolicy` 照搬 mpv demux 默认值（预读 1.0s、后向保留 60s 等）。未来可平行新增其它策略（如参照 VLC 的 `VlcDemuxPolicy`），实现同一接口即可替换。
- **Engine**（`engine.ts`）：持有 MediaSource / 合并 SourceBuffer / 取片泵 / seek 重建 / 缓冲淘汰 / EoS 生命周期；只调用 Policy 与 Transport，不内置决策规则。

> 说明：MSE 不能直接消费裸 `AVPacket`，仍需产出 fMP4 init 段（ftyp + moov）与分片（moof + mdat）；vffmse 去掉的只是 vff「回填成对外字节寻址 MP4」那层样本↔偏移对齐，容器封装层保留。
>
> 按需 seek 对齐 mpv `demux_seek_lavf`：前端把目标秒传给后端，后端参考流传 -1、秒换算 AV_TIME_BASE 微秒、带 `AVSEEK_FLAG_BACKWARD`（失败去 BACKWARD 重试一次，成功后 flush 丢内部缓冲），落点回退到不晚于目标的关键帧。单片边界：起点对齐关键帧；时长（≤2s）/字节（≤8MB）封顶仅作超长 GOP 兜底，达到上限后顺延到下一个关键帧再收片，不在非关键帧硬切。会话为方案甲（A2）：每个 play 请求新建一次 Demuxer，结束即关闭，不跨请求复用句柄。

## 备注

- 前端的历史、收藏等轻量状态保存在 WebView 本地存储；设备档案与媒体缓存由后端落盘到数据目录。
- 播放优先使用浏览器直连 CDN + 本地解密（WebCrypto / MSE）；对受保护或需要兜底的场景改走服务端流媒体代理。
- Linux 原生构建需要 GTK4 + WebKitGTK 6.0 开发库；本项目以 Windows 桌面为主要目标平台。
