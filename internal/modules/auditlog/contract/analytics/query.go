package analytics

import (
	"errors"
	"time"
)

var ErrInvalidQuery = errors.New("invalid analytics query")

// Query 使用北京时间的左闭右开日期区间，避免跨日漏记或重复统计。
type Query struct {
	From, To          time.Time
	Page, PageSize    int
	Keyword           string
	Segment           string
	SortBy, SortOrder string
	Currency          string
}

// ValidRange 限制一次查询的日期和页大小，复用同一口径校验两个视图。
func (q Query) ValidRange() bool {
	return q.From.Before(q.To) && !q.To.After(q.From.AddDate(0, 0, 90)) &&
		q.Page >= 1 && q.PageSize >= 1 && q.PageSize <= 100
}
