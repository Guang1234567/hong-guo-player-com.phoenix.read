package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/beilunyang/openhongguo/sdk"
	"github.com/beilunyang/openhongguo/sdk/model"
)

// 本文件在应用层（本项目后端）复刻参照端 MyDouyin 的 fplay fallback 兜底：
// 主路径（video_tab）只下发不可解的 bytevc2（VVC/H.266）时，从内嵌的
// fallback_api（字节系 VOD fplay）签名地址换 codec_type=3（bytevc1/HEVC）重试，
// 不改动 openhongguo SDK 源码。SDK 仍只负责设备注册、签名与主路径解析；
// 这里通过注入的捕获 Transport 镜像主路径原始 JSON，自行提取 fallback_api、
// 自行解析 fplay 信封与 0xa8 信封地址。

// ---- 原始响应捕获：包装 SDK Transport，镜像播放响应原始 JSON ----

// rawCapture 缓存最近一次播放相关响应的原始载荷，供业务层提取 fallback_api。
type rawCapture struct {
	mu         sync.Mutex
	latestBody []byte
}

// captureTransport 实现 sdk.Transport：转发内层传输，并把看起来像播放模型的
// 响应体镜像到 rawCapture。不修改 SDK 内部任何代码。
type captureTransport struct {
	inner sdk.Transport
	cap   *rawCapture
}

func (t *captureTransport) Do(ctx context.Context, req *sdk.Request) (*sdk.Response, error) {
	resp, err := t.inner.Do(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	if body := resp.Body; len(bytes.TrimSpace(body)) > 0 && looksLikePlaybackBody(body) {
		t.cap.mu.Lock()
		t.cap.latestBody = append([]byte(nil), body...)
		t.cap.mu.Unlock()
	}
	return resp, nil
}

func (c *rawCapture) latest() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.latestBody...)
}

func looksLikePlaybackBody(b []byte) bool {
	s := string(b)
	return strings.Contains(s, "video_model") ||
		strings.Contains(s, "video_list") ||
		strings.Contains(s, "fallback_api") ||
		strings.Contains(s, "video_info")
}

// ---- fallback_api 提取 ----

// extractFallbackAPI 在主路径原始 JSON 中递归查找 fallback_api，兼容直接字符串
// 与嵌套对象 {"fallback_api": "..."} 两种形态；找不到返回空串。
func extractFallbackAPI(raw []byte) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return ""
	}
	var found string
	var walk func(any)
	walk = func(v any) {
		if found != "" {
			return
		}
		switch t := v.(type) {
		case map[string]any:
			if raw, ok := t["fallback_api"]; ok {
				switch x := raw.(type) {
				case string:
					if u := strings.TrimSpace(x); u != "" {
						found = u
					}
				case map[string]any:
					if s, ok := x["fallback_api"].(string); ok {
						if u := strings.TrimSpace(s); u != "" {
							found = u
						}
					}
				}
			}
			for _, child := range t {
				walk(child)
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		case string:
			// video_model 是被包成字符串的 JSON，需二次解包继续向下找 fallback_api。
			if s := strings.TrimSpace(t); strings.HasPrefix(s, "{") {
				var inner any
				if json.Unmarshal([]byte(s), &inner) == nil {
					walk(inner)
				}
			}
		}
	}
	walk(root)
	return found
}

// ---- fplay 兜底请求与解析 ----

// resolveFallbackPlayback 用内嵌签名地址请求 fplay，切换 codec_type=3，解析为
// model.Playback。签名参数全部保留；请求不携带登录态（Cookie / token / Authorization）。
// fallbackCodecCands 是全档 ByteVC2 时依次尝试的编码参数组合。参照端
// （hongguo-android 0.7.25）顺序：codec_type=1 + force_codec=h264 → h265/HEVC；
// codec_type=0 + force_codec=h264 → 旧兼容参数；codec_type=3 → bytevc1。
// 实测只改 codec_type 不加 force_codec，上游仍回 bytevc2。
var fallbackCodecCands = []struct{ codecType, forceCodec string }{
	{codecType: "1", forceCodec: "h264"},
	{codecType: "0", forceCodec: "h264"},
	{codecType: "3", forceCodec: ""},
}

func resolveFallbackPlayback(ctx context.Context, hc *http.Client, rawURL, episodeID string) (*model.Playback, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !allowedFallbackAPIURL(u) {
		return nil, errors.New("media: invalid fallback_api url")
	}
	var lastErr error
	for _, c := range fallbackCodecCands {
		q := u.Query()
		q.Set("codec_type", c.codecType)
		if c.forceCodec != "" {
			q.Set("force_codec", c.forceCodec)
		} else {
			q.Del("force_codec")
		}
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Del("Cookie")
		req.Header.Del("x-tt-token")
		req.Header.Del("Authorization")

		resp, err := hc.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("media: fallback_api HTTP %d", resp.StatusCode)
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		pb, err := parseFallbackPlaybackBody(body, episodeID)
		if err != nil {
			lastErr = err
			continue
		}
		if hasDecodableStream(pb) {
			return pb, nil
		}
		lastErr = errors.New("media: fallback streams still undecodable")
	}
	if lastErr == nil {
		lastErr = errors.New("media: fallback playback unavailable")
	}
	return nil, lastErr
}

// allowedFallbackAPIURL 只放行 https 字节系 VOD 域名，避免签名地址被改成任意端点。
func allowedFallbackAPIURL(u *url.URL) bool {
	if u == nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{".snssdk.com", ".fqnovel.com", ".bytedance.com", ".bytevcloudapi.com", ".toutiaoapi.com", ".qznovelvod.com", ".qnvod.com"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// parseFallbackPlaybackBody 兼容两种信封：fplay 的 video_info.data，以及主路径
// data（video_model_data / video_model 字符串）。
func parseFallbackPlaybackBody(body []byte, episodeID string) (*model.Playback, error) {
	var env struct {
		Code      json.RawMessage `json:"code"`
		VideoInfo struct {
			Data json.RawMessage `json:"data"`
		} `json:"video_info"`
		Data json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(body, &env)

	var obj []byte
	switch {
	case nonEmptyJSON(env.VideoInfo.Data) != nil:
		obj = env.VideoInfo.Data
	case nonEmptyJSON(env.Data) != nil:
		obj = unwrapPlaybackData(env.Data, episodeID)
	default:
		obj = body
	}
	vm, err := videoModelObject(obj)
	if err != nil {
		return nil, err
	}
	return parseFallbackVideoModel(vm, episodeID)
}

// unwrapPlaybackData 解主路径 data.video_model_data[ep].video_model 嵌套；fplay
// 信封不会走到这里，保留兼容以便复用同一段解析。
func unwrapPlaybackData(data json.RawMessage, episodeID string) []byte {
	var entry map[string]json.RawMessage
	if json.Unmarshal(data, &entry) != nil {
		return data
	}
	if vmd, ok := entry["video_model_data"]; ok && nonEmptyJSON(vmd) != nil {
		var nested map[string]json.RawMessage
		if json.Unmarshal(vmd, &nested) == nil {
			entry = nested
		}
	}
	if _, ok := entry["video_model"]; !ok {
		if row, ok := entry[episodeID]; ok {
			var selected map[string]json.RawMessage
			if json.Unmarshal(row, &selected) == nil {
				entry = selected
			}
		}
	}
	if vm, ok := entry["video_model"]; ok {
		return vm
	}
	return data
}

// videoModelObject 解包 video_model（JSON 字符串或对象）。
func videoModelObject(raw json.RawMessage) ([]byte, error) {
	b := bytes.TrimSpace(raw)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("media: playback model is not a string: %w", err)
		}
		b = bytes.TrimSpace([]byte(s))
	}
	if len(b) == 0 || b[0] != '{' {
		return nil, errors.New("media: playback model missing")
	}
	return b, nil
}

// ---- video_list 解析 ----

type fallbackVideoMeta struct {
	Definition string `json:"definition"`
	Quality    string `json:"quality"`
	Codec      string `json:"codec_type"`
	VType      string `json:"vtype"`
	Width      int    `json:"vwidth"`
	Height     int    `json:"vheight"`
	Bitrate    int64  `json:"bitrate"`
	Size       int64  `json:"size"`
}

type fallbackItem struct {
	fallbackVideoMeta
	Meta        fallbackVideoMeta `json:"video_meta"`
	MainURL     string            `json:"main_url"`
	BackupURL   string            `json:"backup_url"`
	BackupURL1  string            `json:"backup_url_1"`
	BackupURL2  string            `json:"backup_url_2"`
	Encrypt     json.RawMessage   `json:"encrypt"`
	EncryptInfo json.RawMessage   `json:"encrypt_info"`
	GearDESKey  string            `json:"gear_des_key"`
	SpadeA      string            `json:"spade_a"`
	Kid         string            `json:"kid"`
	CheckInfo   json.RawMessage   `json:"check_info"`
	Encryption  string            `json:"encryption_method"`
}

func parseFallbackVideoModel(body []byte, episodeID string) (*model.Playback, error) {
	var v struct {
		VideoID    flexText `json:"video_id"`
		Duration   flexNum  `json:"video_duration"`
		URLExpire  flexNum  `json:"url_expire"`
		ExpireTime flexNum  `json:"expire_time"`
		KeySeed    string   `json:"key_seed"`
		VideoList  json.RawMessage `json:"video_list"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, fmt.Errorf("media: fallback model is not JSON: %w", err)
	}
	items, err := fallbackVideoListItems(v.VideoList)
	if err != nil {
		return nil, err
	}

	pb := &model.Playback{
		EpisodeID:       episodeID,
		VideoID:         string(v.VideoID),
		DurationSeconds: int(v.Duration),
	}
	if exp := firstNonZero(int64(v.URLExpire), int64(v.ExpireTime)); exp > 0 {
		pb.ExpiresAt = exp
	}

	var keyMaterial string
	protectedCount := 0
	for _, it := range items {
		st := it.stream(v.KeySeed)
		if st.URL == "" {
			continue
		}
		if st.Protected {
			protectedCount++
		}
		if keyMaterial == "" {
			keyMaterial = it.wrappedKey()
		}
		pb.Streams = append(pb.Streams, st)
	}
	if len(pb.Streams) == 0 {
		return nil, errors.New("media: fallback playback model unavailable")
	}
	// 只有全部流都显式加密才标记受保护；gear_des_key / check_info 单独存在属明文。
	if protectedCount == len(pb.Streams) {
		if keyMaterial == "" {
			return nil, sdk.ErrDRMProtected
		}
		pb.Protected = true
		pb.KeyMaterial = keyMaterial
	}
	return pb, nil
}

// fallbackVideoListItems 读取 video_list：数组或按画质键名组织的对象 map。
func fallbackVideoListItems(raw json.RawMessage) ([]fallbackItem, error) {
	b := nonEmptyJSON(raw)
	if b == nil {
		return nil, nil
	}
	var list []fallbackItem
	if err := json.Unmarshal(b, &list); err == nil {
		return list, nil
	}
	var byKey map[string]fallbackItem
	if err := json.Unmarshal(b, &byKey); err != nil {
		return nil, fmt.Errorf("media: fallback video_list is invalid: %w", err)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]fallbackItem, 0, len(keys))
	for _, k := range keys {
		it := byKey[k]
		if it.Definition == "" && it.Meta.Definition == "" {
			it.Definition = k
		}
		out = append(out, it)
	}
	return out, nil
}

func (it fallbackItem) stream(seed string) model.Stream {
	m := it.Meta
	s := model.Stream{
		Definition: firstNonEmpty(m.Definition, it.Definition),
		Quality:    firstNonEmpty(m.Quality, it.Quality),
		Codec:      firstNonEmpty(m.Codec, it.Codec),
		Width:      firstNonZeroInt(m.Width, it.Width),
		Height:     firstNonZeroInt(m.Height, it.Height),
		Bitrate:    firstNonZeroInt64(m.Bitrate, it.Bitrate),
		Size:       firstNonZeroInt64(m.Size, it.Size),
		HLS:        strings.EqualFold(m.VType, "m3u8") || strings.EqualFold(it.VType, "m3u8"),
		Dash:       strings.EqualFold(m.VType, "dash") || strings.EqualFold(it.VType, "dash"),
	}
	s.URL, s.BackupURL = it.urls(seed)
	s.Protected, s.Encryption = it.protection()
	return s
}

// urls 依次尝试主/备地址，解码后取首个成功地址，再取与之不同的第二个作为备份。
func (it fallbackItem) urls(seed string) (main, backup string) {
	for _, v := range []string{it.MainURL, it.BackupURL, it.BackupURL1, it.BackupURL2} {
		u, err := decodePlaybackURL(v, seed)
		if err != nil {
			continue
		}
		if main == "" {
			main = u
		} else if u != main {
			return main, u
		}
	}
	return main, ""
}

// wrappedKey 取不透明的包装内容密钥（encrypt_info.spade_a 或顶层 spade_a）。
func (it fallbackItem) wrappedKey() string {
	if raw := nonEmptyJSON(it.EncryptInfo); raw != nil && raw[0] == '{' {
		var info struct {
			SpadeA string `json:"spade_a"`
		}
		if json.Unmarshal(raw, &info) == nil && strings.TrimSpace(info.SpadeA) != "" {
			return strings.TrimSpace(info.SpadeA)
		}
	}
	return strings.TrimSpace(it.SpadeA)
}

// protection 判定加密：仅显式 encrypt / encryption_method / kid / spade_a 才算；
// gear_des_key、check_info 单独存在的是明文 PUGC MP4（无 encv/tenc/senc box）。
func (it fallbackItem) protection() (bool, string) {
	method := strings.TrimSpace(it.Encryption)
	if raw := nonEmptyJSON(it.EncryptInfo); raw != nil {
		if raw[0] != '{' {
			return true, method
		}
		var info struct {
			Encrypt bool   `json:"encrypt"`
			Method  string `json:"encryption_method"`
			Kid     string `json:"kid"`
			SpadeA  string `json:"spade_a"`
		}
		if json.Unmarshal(raw, &info) == nil {
			method = firstNonEmpty(strings.TrimSpace(info.Method), method)
			if info.Encrypt || method != "" || info.Kid != "" || info.SpadeA != "" {
				return true, method
			}
		}
	}
	protected := it.SpadeA != "" || it.Kid != "" || method != "" || jsonTruthy(it.Encrypt)
	return protected, method
}

// ---- 地址 0xa8 信封解码（移植自 SDK 同款算法，业务层自用）----

var urlSeedConstants = []byte{
	0x4d, 0xd4, 0xc2, 0xe6, 0xb8, 0x31, 0x62, 0x09, 0x0e, 0x52, 0xb3, 0xc7, 0xa6, 0x73, 0x3b, 0xa4,
	0x1c, 0xb2, 0x46, 0x2b, 0x82, 0x9a, 0xb5, 0x8a, 0x19, 0x6b, 0x39, 0xdb, 0x57, 0x17, 0x75, 0x24,
	0xf4, 0x9b, 0xaf, 0x7f, 0x08, 0xe8, 0xd6, 0x8d, 0x26, 0xa7, 0x2e, 0x37, 0xc1, 0xa9, 0x5a, 0x2f,
	0x1f, 0x05, 0xa5, 0x18, 0x92, 0xae, 0xf2, 0x94, 0x97, 0x32, 0xb6, 0x2a, 0x38, 0xaa, 0xdd, 0x58,
}

// decodePlaybackURL 接受明文地址、Base64 地址或 key_seed 保护的 0xa8 AES-128-CBC 信封。
func decodePlaybackURL(value, seed string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://") {
		return value, nil
	}
	raw, err := decodeURLBase64(value)
	if err != nil || len(raw) == 0 {
		return "", errors.New("media: playback URL is not encoded data")
	}
	if raw[0] == 0xa8 {
		if len(raw) < 20 || raw[2] != 1 || raw[3] != 0 || (len(raw)-4)%aes.BlockSize != 0 {
			return "", errors.New("media: playback URL envelope is invalid")
		}
		seedBytes, err := decodeURLBase64(seed)
		if err != nil || len(seedBytes) == 0 {
			return "", errors.New("media: playback URL seed is missing or invalid")
		}
		first := sha512.Sum512(seedBytes)
		key := sha512.Sum512(append(first[:], urlSeedConstants...))
		block, err := aes.NewCipher(key[:16])
		if err != nil {
			return "", err
		}
		plain := make([]byte, len(raw)-4)
		cipher.NewCBCDecrypter(block, key[16:32]).CryptBlocks(plain, raw[4:])
		if pad := int(plain[len(plain)-1]); pad > 0 && pad <= aes.BlockSize {
			plain = plain[:len(plain)-pad]
		}
		raw = plain
	}
	decoded := strings.TrimSpace(strings.TrimRight(string(raw), "\x00"))
	if !strings.HasPrefix(decoded, "https://") && !strings.HasPrefix(decoded, "http://") {
		return "", errors.New("media: playback URL has no HTTP(S) address")
	}
	return decoded, nil
}

func decodeURLBase64(value string) ([]byte, error) {
	value = strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimSpace(value))
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
}

// ---- 通用 JSON / 标量辅助 ----

func nonEmptyJSON(raw json.RawMessage) json.RawMessage {
	b := bytes.TrimSpace(raw)
	switch string(b) {
	case "", "null", `""`, "{}", "[]":
		return nil
	}
	return b
}

// jsonTruthy 读取模型对布尔标志的几种写法：true / 1 / 非空字符串 / 非空对象或数组。
func jsonTruthy(raw json.RawMessage) bool {
	b := nonEmptyJSON(raw)
	if b == nil {
		return false
	}
	switch strings.ToLower(string(b)) {
	case "true", "1":
		return true
	}
	if b[0] == '"' {
		var s string
		return json.Unmarshal(b, &s) == nil && strings.TrimSpace(s) != ""
	}
	return b[0] == '{' || b[0] == '['
}

// flexText 把字符串或裸数字读成文本。
type flexText string

func (t *flexText) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = flexText(strings.TrimSpace(s))
	} else if string(b) != "null" {
		*t = flexText(b)
	}
	return nil
}

// flexNum 把数字或数字字符串读成整数；其余记 0。
type flexNum int64

func (n *flexNum) UnmarshalJSON(b []byte) error {
	var f float64
	if json.Unmarshal(bytes.Trim(bytes.TrimSpace(b), `"`), &f) == nil {
		*n = flexNum(f)
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func firstNonZeroInt(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func firstNonZeroInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

// hasDecodableStream 报告模型是否至少含一条有地址且编码可解的流。
func hasDecodableStream(pb *model.Playback) bool {
	if pb == nil {
		return false
	}
	for _, st := range pb.Streams {
		if strings.TrimSpace(st.URL) == "" && strings.TrimSpace(st.BackupURL) == "" {
			continue
		}
		if !isUnsupportedCodec(st.Codec) {
			return true
		}
	}
	return false
}

// relaxClearStreams 纠偏 SDK 严口径的误判：SDK 内部 ParsePlayback 会把仅带
// gear_des_key / check_info 的明文 PUGC MP4 也标成 Protected。我方在 media 层按
// 显式加密标记复核——没有 encryption_method 也没有 spade_a 密钥材料时，整条模型
// 按明文处理，不派生 ContentKey。判据与 MyDouyin 业务层 protection() 对齐。
func relaxClearStreams(pb *model.Playback) {
	if pb == nil {
		return
	}
	hasKey := strings.TrimSpace(pb.KeyMaterial) != ""
	hasMethod := false
	for i := range pb.Streams {
		if strings.TrimSpace(pb.Streams[i].Encryption) != "" {
			hasMethod = true
			break
		}
	}
	if hasKey || hasMethod {
		return
	}
	pb.Protected = false
	pb.KeyMaterial = ""
	for i := range pb.Streams {
		pb.Streams[i].Protected = false
		pb.Streams[i].Encryption = ""
	}
}
