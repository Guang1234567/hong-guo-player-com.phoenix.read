在 Wails 3 的项目里，`FORMAT=nsis`（默认）和 `FORMAT=msix` 的差别可以按下面几条来看（基于官方文档）：

## 产物文件
- **NSIS**：输出 `bin/<AppName>-<arch>-installer.exe`，是一个传统的自包含安装向导。构建会调用 NSIS 脚本、附带 WebView2 引导程序；源码在 `build/windows/nsis/` 下。
- **MSIX**：输出 `bin/<AppName>-<arch>.msix`，是微软现代应用包，不是传统 exe 安装向导；需要 `makeappx.exe` 等 MSIX 工具链（任务 `wails3 task install:msix:tools` 可安装工具）。

## 自定义能力
- **NSIS**：可直接改 `project.nsi`，自定义安装界面、许可协议、安装目录选择、桌面/开始菜单快捷方式、文件关联、自定义注册表逻辑等，自由度很高。
- **MSIX**：主要由包清单（manifest）控制，适合商店规范；传统安装向导流程、任意自定义脚本会受限，不能像 NSIS 那样随意写安装时脚本。

## 部署与商店
- **NSIS**：普通网页分发、内网分发很方便；提交微软商店时它属于 Win32 EXE，需要自己做好签名、静默安装等要求。
- **MSIX**：原生支持 Microsoft Store 提交，商店可代为重签名；也适合企业 MDM、App Installer 自动更新；具备包身份，能使用推送通知、共享目标等依赖包标识的 Windows 功能。

## 运行、更新与卸载
- **NSIS**：普通 Win32 程序模型，文件和注册表直接落在常规位置；卸载质量取决于脚本写得好不好，有残留风险；更新一般由业务或自己写更新逻辑。
- **MSIX**：有虚拟化/容器模型，安装目录受保护，二进制运行时不被修改；卸载更干净；支持 MSIX 原生更新机制（`.appinstaller`）；权限模型要看是 Full Trust 还是 AppContainer。

## 签名要求
- **NSIS EXE**：对外分发一般需要 Authenticode 签名规避 SmartScreen 警告。
- **MSIX**：商店提交时商店会重签；商店外分发仍需要合适签名，并且发布者名称要和证书匹配。

## 适用选择
- 想给普通用户下载安装、灵活自定义安装流程 → **NSIS（默认）**
- 目标是微软商店、企业托管部署、干净卸载、利用现代 Windows 包功能 → **MSIX**