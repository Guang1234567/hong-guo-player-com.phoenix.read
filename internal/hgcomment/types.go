package hgcomment

import "time"

// Comment 是一条主评论或回复线程里的回复。
type Comment struct {
	ID         string    `json:"id"`
	Author     string    `json:"author"`
	AvatarURL  string    `json:"avatar_url,omitempty"`
	Text       string    `json:"text"`
	CreatedAt  time.Time `json:"created_at"`
	Likes      int64     `json:"likes"`
	ReplyCount int64     `json:"reply_count"`
	// Score 仅剧评（series review）携带，10 分制。
	Score string `json:"score,omitempty"`
	// ReplyTo 仅嵌套回复携带，回复目标用户昵称。
	ReplyTo string `json:"reply_to,omitempty"`
}

// CommentPage 是评论/回复一页的返回。
type CommentPage struct {
	Items      []Comment `json:"items"`
	Total      int64     `json:"total"`
	Cursor     string    `json:"cursor,omitempty"`
	HasMore    bool      `json:"has_more"`
	Score      string    `json:"score,omitempty"`
	ScoreCount int64     `json:"score_count,omitempty"`
}
