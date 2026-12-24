package main

import (
	"context"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media"
)

// VffGoSessionInfo 是 OpenSession 返回给前端的会话句柄：媒体绝对地址与会话 token。
// 不含任何上游凭证（play_url/keyHex/codec 等），凭证由后端内聚持有。
type VffGoSessionInfo struct {
	Token    string `json:"token"`
	MediaURL string `json:"media_url"`
}

// vffGoBinding 是 vffgo 通路的 Wails RPC 服务：只向前端暴露会话建立与释放。
// listener 生命周期、查表与内核分发都在 media 子包；本服务是薄 RPC 出口，
// 与 /api/vffgo/open|close HTTP endpoint 并列。
type vffGoBinding struct {
	mediaSvc *media.Service
}

// OpenSession 建立一条 vffgo 会话：按 token 查主表 entry、开独立随机端口子 mux，
// 返回媒体绝对地址。token 即 play 解析阶段下发的 stream 钥匙，不透传上游凭证。
func (b *vffGoBinding) OpenSession(token string) (VffGoSessionInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	mediaURL, sessionToken, err := b.mediaSvc.OpenVffGoSession(ctx, token)
	if err != nil {
		return VffGoSessionInfo{}, err
	}
	return VffGoSessionInfo{Token: sessionToken, MediaURL: mediaURL}, nil
}

// CloseSession 释放 vffgo 会话：关闭 listener 并摘除句柄；内核会话与缓存不清。
func (b *vffGoBinding) CloseSession(token string) {
	b.mediaSvc.CloseVffGoSession(token)
}
