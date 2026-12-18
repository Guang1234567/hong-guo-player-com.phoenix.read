module github.com/Guang1234567/hong-guo-player-com.phoenix.read

go 1.26.0

require (
	github.com/Eyevinn/mp4ff v0.64.0
	github.com/beilunyang/openhongguo v0.0.0-00010101010101-000000000000
	github.com/wailsapp/wails/v3 v3.0.0
	golang.org/x/sys v0.48.0
)

require (
	github.com/adrg/xdg v0.5.3 // indirect
	github.com/coder/websocket v1.8.14 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/godbus/dbus/v5 v5.2.2 // indirect
	github.com/mattn/go-colorable v0.1.14 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
)

// 协议 SDK : Guang1234567/openhongguo 含上游社区兼容修复，
replace github.com/beilunyang/openhongguo => github.com/Guang1234567/openhongguo v0.4.2-0.20261218144944-c7eff22c7f60
