package hgcomment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const maxCommentItemsPage = 100

var errInvalidCommentResponse = errors.New("评论服务返回的数据格式异常")

func decodeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func mapField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[key].(map[string]any)
	return v
}

func sliceField(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	v, _ := m[key].([]any)
	return v
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

// stringAnyField 兼容上游把评分下发成 JSON number / float64 的情况，
// 均分 credibility_score 实测为 number（8.6），book_info.score 为字符串。
func stringAnyField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

func int64Field(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	switch v := m[key].(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case int64:
		return v, true
	case int:
		return int64(v), true
	}
	return 0, false
}

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func parseTimestamp(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	if ts >= 1e12 {
		return time.UnixMilli(ts)
	}
	return time.Unix(ts, 0)
}

func truncateRunes(s string, maxRunes int) string {
	if len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func validateJSONCursor(cursor string) (int64, error) {
	if len(cursor) > 8192 {
		return 0, errors.New("hg: invalid comment cursor")
	}
	if cursor == "" {
		return 0, nil
	}
	obj, err := decodeJSONObject([]byte(cursor))
	if err != nil {
		return 0, errors.New("hg: invalid comment cursor json")
	}
	session := stringField(obj, "session_id")
	if session == "" || len(session) > 200 {
		return 0, errors.New("hg: invalid comment cursor session")
	}
	offset, ok := int64Field(obj, "offset")
	if !ok || offset < 0 || offset > 10_000_000 {
		return 0, errors.New("hg: invalid comment cursor offset")
	}
	return offset, nil
}

func validateNumCursor(cursor string) (int64, error) {
	if len(cursor) > 32 {
		return 0, errors.New("hg: invalid reply cursor")
	}
	if cursor == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || n < 0 || n > 10_000_000 {
		return 0, errors.New("hg: invalid reply cursor value")
	}
	return n, nil
}

func isValidAvatarURL(s string) bool {
	if len(s) == 0 || len(s) > 4096 {
		return false
	}
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

func decodeCommentData(raw []byte) (map[string]any, error) {
	root, err := decodeJSONObject(raw)
	if err != nil || !json.Valid(raw) {
		return nil, fmt.Errorf("%w: %s", errInvalidCommentResponse, previewCommentRaw(raw))
	}
	code, codeOK := int64Field(root, "code")
	if !codeOK {
		code, codeOK = int64Field(root, "Code")
	}
	if !codeOK {
		return nil, fmt.Errorf("%w: %s", errInvalidCommentResponse, previewCommentRaw(raw))
	}
	if code != 0 {
		return nil, fmt.Errorf("评论服务拒绝了请求（错误码 %d）: %s", code, previewCommentRaw(raw))
	}
	data := mapField(root, "data")
	if data == nil {
		return nil, fmt.Errorf("%w: %s", errInvalidCommentResponse, previewCommentRaw(raw))
	}
	return data, nil
}

func previewCommentRaw(raw []byte) string {
	if len(raw) == 0 {
		return "<empty>"
	}
	const max = 200
	if len(raw) > max {
		raw = raw[:max]
	}
	return strings.ReplaceAll(string(raw), "\n", " ")
}

func parseCommentListResponse(raw []byte, seriesID, groupID, cursor string, seriesDim bool) (CommentPage, error) {
	data, err := decodeCommentData(raw)
	if err != nil {
		return CommentPage{}, err
	}

	prevOffset, err := validateJSONCursor(cursor)
	if err != nil {
		return CommentPage{}, err
	}

	info := mapField(data, "common_list_info")
	if info == nil {
		info = mapField(data, "comment_list_info")
	}
	hasMore := boolField(info, "has_more")
	nextCursor := stringField(info, "cursor")
	if hasMore {
		nextOffset, cerr := validateJSONCursor(nextCursor)
		if cerr != nil || nextCursor == cursor || nextOffset <= prevOffset {
			hasMore = false
			nextCursor = ""
		}
	} else {
		nextCursor = ""
	}

	rows := sliceField(data, "data_list")
	items := make([]Comment, 0, min(len(rows), maxCommentItemsPage))
	seen := make(map[string]struct{}, len(rows))
	for i := 0; i < len(rows) && i < maxCommentItemsPage; i++ {
		row, _ := rows[i].(map[string]any)
		if row == nil {
			continue
		}
		cm := mapField(row, "comment")
		if cm == nil {
			continue
		}
		common := mapField(cm, "common")
		expand := mapField(cm, "expand")
		if common == nil {
			continue
		}
		if gid := stringField(common, "group_id"); gid != "" && gid != groupID {
			return CommentPage{}, errors.New("hg: comment group mismatch")
		}
		if bid := stringField(expand, "book_id"); bid != "" && bid != seriesID {
			return CommentPage{}, errors.New("hg: comment series mismatch")
		}
		if status, hasStatus := int64Field(common, "status"); hasStatus && status != 1 {
			continue
		}
		id := stringField(cm, "comment_id")
		text := stringField(mapField(common, "content"), "text")
		if id == "" || len(id) > 120 || text == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		base := mapField(mapField(common, "user_info"), "base_info")
		author := truncateRunes(stringField(base, "user_name"), 200)
		if author == "" {
			author = "红果用户"
		}
		avatar := stringField(base, "user_avatar")
		if avatar == "" {
			avatar = stringField(base, "expand_user_avatar")
		}
		if !isValidAvatarURL(avatar) {
			avatar = ""
		}

		stat := mapField(cm, "stat")
		likes, hasLikes := int64Field(stat, "digg_count")
		if !hasLikes {
			likes, hasLikes = int64Field(mapField(row, "stat"), "digg_count")
		}
		if !hasLikes {
			likes, hasLikes = int64Field(expand, "digg_count")
		}
		if !hasLikes {
			likes, _ = int64Field(common, "digg_count")
		}
		if likes < 0 {
			likes = 0
		}
		replyCount, _ := int64Field(stat, "reply_count")
		if replyCount < 0 {
			replyCount = 0
		}
		createdTS, _ := int64Field(common, "create_timestamp")

		var score string
		if seriesDim {
			score = stringField(expand, "score")
		}

		items = append(items, Comment{
			ID:         id,
			Author:     author,
			AvatarURL:  avatar,
			Text:       truncateRunes(text, 20000),
			CreatedAt:  parseTimestamp(createdTS),
			Likes:      likes,
			ReplyCount: replyCount,
			Score:      score,
		})
	}

	total, _ := int64Field(info, "total")
	if total < 0 {
		total = 0
	}
	page := CommentPage{
		Items:   items,
		Total:   total,
		Cursor:  nextCursor,
		HasMore: hasMore,
	}
	if seriesDim {
		extra := mapField(data, "extra")
		if extra != nil {
			s := stringAnyField(mapField(extra, "book_info"), "score")
			if s == "" {
				s = stringAnyField(extra, "credibility_score")
			}
			page.Score = s
			cnt, _ := int64Field(extra, "score_cnt")
			if cnt <= 0 {
				cnt, _ = int64Field(extra, "credibility_score_count")
			}
			if cnt > 0 {
				page.ScoreCount = cnt
			}
		}
	}
	return page, nil
}

func parseReplyListResponse(raw []byte, seriesID, groupID, cursor string) (CommentPage, error) {
	data, err := decodeCommentData(raw)
	if err != nil {
		return CommentPage{}, err
	}

	prevNum, err := validateNumCursor(cursor)
	if err != nil {
		return CommentPage{}, err
	}

	if parent := mapField(data, "comment"); parent != nil {
		if bid := stringField(mapField(parent, "expand"), "book_id"); bid != "" && bid != seriesID {
			return CommentPage{}, errors.New("hg: reply series mismatch")
		}
		if gid := stringField(mapField(parent, "common"), "group_id"); gid != "" && gid != groupID {
			return CommentPage{}, errors.New("hg: reply group mismatch")
		}
	}

	info := mapField(data, "comment_list_info")
	hasMore := boolField(info, "has_more")
	nextCursor := stringField(info, "cursor")
	if hasMore {
		nextNum, cerr := validateNumCursor(nextCursor)
		if cerr != nil || nextNum <= prevNum {
			hasMore = false
			nextCursor = ""
		}
	} else {
		nextCursor = ""
	}

	rows := sliceField(data, "reply_list")
	items := make([]Comment, 0, min(len(rows), maxCommentItemsPage))
	seen := make(map[string]struct{}, len(rows))
	for i := 0; i < len(rows) && i < maxCommentItemsPage; i++ {
		row, _ := rows[i].(map[string]any)
		if row == nil {
			continue
		}
		common := mapField(row, "Common")
		if common == nil {
			common = mapField(row, "common")
		}
		if common == nil {
			continue
		}
		id := stringField(row, "reply_id")
		text := stringField(mapField(common, "content"), "text")
		if id == "" || len(id) > 120 || text == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		base := mapField(mapField(common, "user_info"), "base_info")
		author := truncateRunes(stringField(base, "user_name"), 200)
		if author == "" {
			author = "红果用户"
		}
		avatar := stringField(base, "user_avatar")
		if avatar == "" {
			avatar = stringField(base, "expand_user_avatar")
		}
		if !isValidAvatarURL(avatar) {
			avatar = ""
		}

		stat := mapField(row, "stat")
		likes, _ := int64Field(stat, "digg_count")
		if likes < 0 {
			likes = 0
		}
		replyCount, _ := int64Field(stat, "reply_count")
		if replyCount < 0 {
			replyCount = 0
		}
		createdTS, _ := int64Field(common, "create_timestamp")

		var replyTo string
		toReplyID := stringField(row, "reply_to_reply_id")
		if toReplyID != "" && toReplyID != "0" {
			toBase := mapField(mapField(row, "reply_to_user_info"), "base_info")
			replyTo = truncateRunes(stringField(toBase, "user_name"), 200)
		}

		items = append(items, Comment{
			ID:         id,
			Author:     author,
			AvatarURL:  avatar,
			Text:       truncateRunes(text, 20000),
			CreatedAt:  parseTimestamp(createdTS),
			Likes:      likes,
			ReplyCount: replyCount,
			ReplyTo:    replyTo,
		})
	}

	total, _ := int64Field(info, "total")
	if total < 0 {
		total = 0
	}
	return CommentPage{
		Items:   items,
		Total:   total,
		Cursor:  nextCursor,
		HasMore: hasMore,
	}, nil
}
