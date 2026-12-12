# ffmpeg 9.1.0 共享库（windows-x64，vff 路线内置依赖）

本目录随程序一并分发，vff（libavformat/libavcodec/libavutil 动态加载）路线直接依赖这里的
dll，不再回退机器上其它 ffmpeg 发行版。

## 目录布局

- `lib/ffmpeg/9.1.0/windows-x64/`：64 位 Windows 共享库。
- 后端解析顺序：环境变量 `HGPP_FFMPEG_DLL_DIR` → 本内置目录（exe 同级 / exe 上级 / 工作目录）
  → PATH 上其它 ffmpeg 发行版兜底。

## 保留范围（按 PE 导入表实测闭包，非按功能猜测）

共 62 个 dll、约 127MB。本路线只做解封装、库内 CENC 解密、库内重封装成 fMP4，
**不解码像素、不编码**；但这份 Windows shared 版 `avcodec-63.dll` 在编译时把下列
编解码 / 图像 / 图形库**静态链接进了自己的 PE 标准导入表**。Windows 在 `LoadLibrary`
阶段就会逐条解析这些导入表，缺任一文件都会报 126（The specified module could not be
found），哪怕 remux 流程根本不调用对应的编解码功能。因此下面这些库不能凭"用不到"删除：

- **核心库**：`avformat-63.dll`、`avcodec-63.dll`、`avutil-61.dll`、`swscale-10.dll`、`swresample-7.dll`
- **TLS / 压缩 / 文本**：`libssl-3-x64.dll`、`libcrypto-3-x64.dll`、`zlib.dll`、`libbz2.dll`、
  `liblzma.dll`、`brotlicommon.dll`、`brotlidec.dll`、`brotlienc.dll`、`iconv.dll`、`charset.dll`、
  `libexpat.dll`、`libxml2.dll`、`ffi-8.dll`、`intl-8.dll`、`pcre2-8.dll`
- **视频编解码（avcodec 导入表硬链）**：`aom.dll`、`dav1d.dll`、`hwy.dll`、`libx264-164.dll`、
  `libx265.dll`、`openh264-8.dll`、`SvtAv1Enc.dll`
- **音频编解码（硬链）**：`opus.dll`、`vorbis.dll`、`ogg.dll`、`libmp3lame.dll`、`libmpg123-0.dll`
- **图像格式（硬链）**：`jxl.dll`、`jxl_cms.dll`、`jxl_threads.dll`、`jpeg8.dll`、`libpng16.dll`、
  `libwebp.dll`、`libwebpmux.dll`、`libsharpyuv.dll`
- **矢量 / 字体 / 文本渲染（硬链）**：`cairo.dll`、`pixman-1-0.dll`、`glib-2.0-0.dll`、
  `gobject-2.0-0.dll`、`gmodule-2.0-0.dll`、`gio-2.0-0.dll`、`gdk_pixbuf-2.0-0.dll`、
  `pango-1.0-0.dll`、`pangocairo-1.0-0.dll`、`pangoft2-1.0-0.dll`、`pangowin32-1.0-0.dll`、
  `fontconfig-1.dll`、`freetype.dll`、`fribidi-0.dll`、`graphite2.dll`、`harfbuzz.dll`、
  `rsvg-2-2.dll`、`icudt79.dll`、`icuuc79.dll`
- **MSVC 运行库**：`msvcp140.dll`、`vcruntime140.dll`、`vcruntime140_1.dll`

### 已剥离（导入表未引用，可安全删除）

`avdevice-63.dll`、`avfilter-12.dll`，以及 GUI/字体上层、图像/音频冗余格式、测试与工具类
dll（SDL、tcl/tk、sqlite3、jpeg-turbo、tiff、webp 解码/编码冗余件、ICU 测试/数据拆分件、
libusb、vulkan、mpdec 等）。

> 精简判定方法：从五枚核心 dll 出发，递归解析各自 PE 的标准导入表与延迟加载表，排除
> Windows 系统自带 dll（kernel32/ntdll/user32/ws2_32/ole32/bcrypt/api-ms-win-* 等），
> 得到的非系统闭包即必须保留集。校验时需在**清空 PATH** 的环境下加载，避免机器上其它
> ffmpeg 发行版在 PATH 里兜底、掩盖目录内缺失依赖。

## 升级 ffmpeg 大版本

1. 替换本目录 dll，按上述导入表闭包方法重新归集；
2. 同步 `internal/media/vff/bind_windows.go` 顶部 `avformatDLL/avcodecDLL/avutilDLL` 版本后缀；
3. 同步 `internal/media/service.go` 的 `vffLibRel` 目录版本号；
4. 跑 `go test ./internal/media/vff/ -run TestBuiltinLibLoads -count=1` 校验依赖闭包可加载；
5. 真机开一条加密 https 流，确认运行期延迟加载依赖未被误删。

## 来源

本机 mise 安装 `D:\Applications\mise\installs\ffmpeg\9.1.0\.mise-bins`（Windows shared build），
按上述导入表闭包归集、精简而成。
