package hgcomment

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultCommentOrigin = "https://api5-normal-sinfonlineb.fqnovel.com"
	commentUserAgent     = "com.phoenix.read/73532 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)"
	maxCommentRespBytes  = 2 << 20
	commentPageSize      = 20
	seriesCommentSize    = 10
	replyPageSize        = 10
)

// Client 是红果评论 / 回复的只读匿名客户端，独立于主播放 SDK 的签名体系。
type Client struct {
	mu            sync.Mutex
	profilePath   string
	httpClient    *http.Client
	commentDevice string
	commentIID    string
}

// NewClient 创建评论客户端。profilePath 为 SDK 持久化设备文件路径，
// 用于复用已注册的 device_id / install_id；读取不到则随机生成兜底。
func NewClient(profilePath string) *Client {
	return &Client{
		profilePath: profilePath,
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ListEpisodeComments 拉取某一集的本集评论。
func (c *Client) ListEpisodeComments(ctx context.Context, seriesID, episodeID, cursor string) (CommentPage, error) {
	seriesID = strings.TrimSpace(seriesID)
	episodeID = strings.TrimSpace(episodeID)
	cursor = strings.TrimSpace(cursor)
	if !isNumericID(seriesID) || !isNumericID(episodeID) {
		return CommentPage{}, errors.New("hg: invalid series or episode id")
	}
	if _, err := validateJSONCursor(cursor); err != nil {
		return CommentPage{}, err
	}
	payload := map[string]any{
		"aid":               8662,
		"comment_source":    4,
		"server_channel":    18,
		"group_id":          episodeID,
		"group_type":        30,
		"comment_type":      4,
		"sort":              1,
		"need_count":        true,
		"count":             commentPageSize,
		"cursor":            cursor,
		"compliance_status": 0,
		"business_param": map[string]any{
			"book_id":  seriesID,
			"req_type": 0,
		},
	}
	raw, err := c.postCommentAPI(ctx, "comment/list/"+url.PathEscape(episodeID), payload, 4, 18)
	if err != nil {
		return CommentPage{}, err
	}
	return parseCommentListResponse(raw, seriesID, episodeID, cursor, false)
}

// ListSeriesComments 拉取某部剧的剧评。
func (c *Client) ListSeriesComments(ctx context.Context, seriesID, cursor string) (CommentPage, error) {
	seriesID = strings.TrimSpace(seriesID)
	cursor = strings.TrimSpace(cursor)
	if !isNumericID(seriesID) {
		return CommentPage{}, errors.New("hg: invalid series id")
	}
	if _, err := validateJSONCursor(cursor); err != nil {
		return CommentPage{}, err
	}
	payload := map[string]any{
		"comment_source": 1,
		"server_channel": 34,
		"group_id":       seriesID,
		"group_type":     1,
		"comment_type":   2,
		"sort":           1,
		"count":          seriesCommentSize,
		"business_param": map[string]any{
			"book_id":    seriesID,
			"need_count": true,
			"real_level": 2,
			"req_type":   0,
		},
	}
	if cursor != "" {
		payload["cursor"] = cursor
	}
	raw, err := c.postCommentAPI(ctx, "comment/list/"+url.PathEscape(seriesID), payload, 1, 34)
	if err != nil {
		return CommentPage{}, err
	}
	return parseCommentListResponse(raw, seriesID, seriesID, cursor, true)
}

// ListEpisodeReplies 拉取某条本集评论的回复线程。
func (c *Client) ListEpisodeReplies(ctx context.Context, seriesID, episodeID, commentID, cursor string) (CommentPage, error) {
	seriesID = strings.TrimSpace(seriesID)
	episodeID = strings.TrimSpace(episodeID)
	commentID = strings.TrimSpace(commentID)
	cursor = strings.TrimSpace(cursor)
	if !isNumericID(seriesID) || !isNumericID(episodeID) || commentID == "" {
		return CommentPage{}, errors.New("hg: invalid reply parameters")
	}
	if _, err := validateNumCursor(cursor); err != nil {
		return CommentPage{}, err
	}
	payload := map[string]any{
		"aid":               8662,
		"comment_id":        commentID,
		"comment_source":    504,
		"comment_type":      4,
		"compliance_status": 0,
		"count":             replyPageSize,
		"cursor":            cursor,
		"group_id":          episodeID,
		"group_type":        30,
		"server_channel":    18,
		"business_param": map[string]any{
			"book_id":    seriesID,
			"need_count": false,
		},
	}
	raw, err := c.postCommentAPI(ctx, "reply/list/"+url.PathEscape(commentID), payload, 504, 18)
	if err != nil {
		return CommentPage{}, err
	}
	return parseReplyListResponse(raw, seriesID, episodeID, cursor)
}

// ListSeriesReplies 拉取某条剧评的回复线程。
func (c *Client) ListSeriesReplies(ctx context.Context, seriesID, commentID, cursor string) (CommentPage, error) {
	seriesID = strings.TrimSpace(seriesID)
	commentID = strings.TrimSpace(commentID)
	cursor = strings.TrimSpace(cursor)
	if !isNumericID(seriesID) || commentID == "" {
		return CommentPage{}, errors.New("hg: invalid series reply parameters")
	}
	if _, err := validateNumCursor(cursor); err != nil {
		return CommentPage{}, err
	}
	payload := map[string]any{
		"comment_id":     commentID,
		"comment_source": 501,
		"comment_type":   2,
		"count":          replyPageSize,
		"group_id":       seriesID,
		"group_type":     1,
		"server_channel": 34,
		"business_param": map[string]any{
			"book_id":    seriesID,
			"need_count": cursor == "",
			"real_level": 2,
			"req_type":   0,
		},
	}
	if cursor != "" {
		payload["cursor"] = cursor
	}
	raw, err := c.postCommentAPI(ctx, "reply/list/"+url.PathEscape(commentID), payload, 501, 34)
	if err != nil {
		return CommentPage{}, err
	}
	return parseReplyListResponse(raw, seriesID, seriesID, cursor)
}

func (c *Client) postCommentAPI(ctx context.Context, relPath string, payload map[string]any, source, channel int) ([]byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	nowMs := time.Now().UnixMilli()
	deviceID, iid := c.identity()
	encodedQuery := buildCommentQuery(nowMs, deviceID, iid)

	var nonce [11]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}

	fullURL := fmt.Sprintf("%s/novel/commentapi/%s/v1/?%s", defaultCommentOrigin, relPath, encodedQuery)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, errors.New("hg: build comment request failed")
	}
	req.Header.Set("User-Agent", commentUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-XS-From-Web", "0")
	req.Header.Set("Sdk-Version", "2")
	req.Header.Set("Comment-Source", strconv.Itoa(source))
	req.Header.Set("Server-Channel", strconv.Itoa(channel))
	for k, v := range fqCommentSignHeaders(encodedQuery, nowMs, nonce[:]) {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("hg: comment transport failed")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("hg: authentication required")
	case http.StatusTooManyRequests:
		return nil, errors.New("hg: rate limited")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("评论服务请求失败（HTTP %d）", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCommentRespBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("hg: read comment response failed")
	}
	if len(raw) > maxCommentRespBytes {
		return nil, errInvalidCommentResponse
	}
	return raw, nil
}

func buildCommentQuery(nowMs int64, deviceID, iid string) string {
	params := map[string]string{
		"_rticket":              strconv.FormatInt(nowMs, 10),
		"ac":                    "wifi",
		"aid":                   "8662",
		"app_name":              "novelread",
		"channel":               "update_64",
		"device_brand":          "Redmi",
		"device_id":             deviceID,
		"device_platform":       "android",
		"device_type":           "25053RT47C",
		"dpi":                   "520",
		"iid":                   iid,
		"language":              "zh",
		"manifest_version_code": "73532",
		"os":                    "android",
		"os_api":                "36",
		"os_version":            "16",
		"resolution":            "1280*2772",
		"ssmix":                 "a",
		"update_version_code":   "73532",
		"version_code":          "73532",
		"version_name":          "7.3.5.32",
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(url.QueryEscape(params[k]))
	}
	return sb.String()
}

func (c *Client) identity() (deviceID, iid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if isNumericID(c.commentDevice) && isNumericID(c.commentIID) {
		return c.commentDevice, c.commentIID
	}
	if c.profilePath != "" {
		if raw, err := os.ReadFile(c.profilePath); err == nil {
			var p struct {
				DeviceID   string `json:"device_id"`
				InstallID  string `json:"install_id"`
				DeviceIDS  string `json:"device_id_str"`
				InstallIDS string `json:"install_id_str"`
			}
			if json.Unmarshal(raw, &p) == nil {
				if p.DeviceIDS != "" {
					p.DeviceID = p.DeviceIDS
				}
				if p.InstallIDS != "" {
					p.InstallID = p.InstallIDS
				}
				if isNumericID(p.DeviceID) {
					c.commentDevice = p.DeviceID
				}
				if isNumericID(p.InstallID) {
					c.commentIID = p.InstallID
				}
			}
		}
	}
	if !isNumericID(c.commentDevice) {
		c.commentDevice = randomNumericID()
	}
	if !isNumericID(c.commentIID) {
		c.commentIID = randomNumericID()
	}
	return c.commentDevice, c.commentIID
}

func randomNumericID() string {
	var b [18]byte
	_, _ = rand.Read(b[:])
	var sb strings.Builder
	sb.Grow(19)
	sb.WriteByte('7')
	for _, v := range b {
		sb.WriteByte('0' + (v % 10))
	}
	return sb.String()
}

func isNumericID(s string) bool {
	if len(s) < 6 || len(s) > 30 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
