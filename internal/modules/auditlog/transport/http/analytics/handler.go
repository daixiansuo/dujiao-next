package analytics

import (
	"context"
	"errors"
	"strings"
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/dujiao-next/internal/platform/http/ginutil"
	"github.com/dujiao-next/internal/platform/http/response"

	"github.com/gin-gonic/gin"
)

type Reader interface {
	Customers(context.Context, contract.Query) (contract.CustomerResult, error)
	Risks(context.Context, contract.Query) (contract.RiskResult, error)
}

// 两个视图使用独立权限，日志查询权限不隐含消费统计的读取权限。
func RegisterAdminRoutes(admin gin.IRoutes, reader Reader) {
	admin.GET("/customer-activity", queryHandler(30, reader.Customers))
	admin.GET("/login-risks", queryHandler(7, reader.Risks))
}

func queryHandler[T any](days int, read func(context.Context, contract.Query) (T, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		q, err := parseQuery(c, days, time.Now())
		if err != nil {
			ginutil.RespondError(c, response.CodeBadRequest, "error.bad_request", nil)
			return
		}
		data, err := read(c.Request.Context(), q)
		switch {
		case errors.Is(err, contract.ErrInvalidQuery):
			ginutil.RespondError(c, response.CodeBadRequest, "error.bad_request", nil)
		case err != nil:
			ginutil.RespondError(c, response.CodeInternal, "error.user_analytics_fetch_failed", err)
		default:
			response.Success(c, data)
		}
	}
}

// 页面按北京时间选择含首尾的自然日。统一转换为半开区间，避免丢失最后一秒的记录。
func parseQuery(c *gin.Context, days int, now time.Time) (contract.Query, error) {
	loc := time.FixedZone("UTC+8", 8*3600)
	today := now.In(loc)
	end := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, loc)
	start := end.AddDate(0, 0, 1-days)
	from, to := c.Query("from"), c.Query("to")
	if from != "" || to != "" {
		var err error
		start, err = time.ParseInLocation(time.DateOnly, from, loc)
		if err != nil {
			return contract.Query{}, contract.ErrInvalidQuery
		}
		end, err = time.ParseInLocation(time.DateOnly, to, loc)
		if err != nil || start.Year() < 1 || end.Year() >= 9999 {
			return contract.Query{}, contract.ErrInvalidQuery
		}
	}
	page, size := ginutil.ParsePagination(c)
	q := contract.Query{
		From: start, To: end.AddDate(0, 0, 1), Page: page, PageSize: size,
		Keyword:   strings.TrimSpace(c.Query("keyword")),
		Segment:   strings.TrimSpace(c.Query("segment")),
		SortBy:    strings.TrimSpace(c.Query("sort_by")),
		SortOrder: strings.TrimSpace(c.Query("sort_order")),
		Currency:  strings.TrimSpace(c.Query("currency")),
	}
	if !q.ValidRange() || len(q.Keyword) > 320 || len(q.Segment) > 32 || len(q.SortBy) > 32 || len(q.SortOrder) > 4 || len(q.Currency) > 12 {
		return contract.Query{}, contract.ErrInvalidQuery
	}
	return q, nil
}
