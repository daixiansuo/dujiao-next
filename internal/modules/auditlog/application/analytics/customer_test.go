package analytics

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
)

type customerTestStore struct{ RiskStore }

func (customerTestStore) CustomerActivity(context.Context, contract.Query) ([]contract.CustomerRow, []contract.CustomerTrend, error) {
	return []contract.CustomerRow{
		{UserID: 2, LoginDays: 7, OrderCount: 5, PurchaseDays: 1, TotalDays: 1, TotalOrders: 5, LastPurchase: "2026-03-31 12:10:00"},
		{UserID: 1, LoginDays: 7, OrderCount: 3, PurchaseDays: 3, TotalDays: 3, TotalOrders: 3, LastPurchase: "2026-03-31 12:10:00"},
	}, nil, nil
}

func TestCustomersQuery(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	q := contract.Query{From: from, To: from.AddDate(0, 0, 90), Page: 1, PageSize: 1, SortBy: "login_days"}
	svc := NewService(customerTestStore{})
	result, err := svc.Customers(t.Context(), q)
	if err != nil || result.Total != 2 || len(result.Trend) != 90 || len(result.Items) != 1 || result.Items[0].UserID != 1 {
		t.Fatalf("首次查询失败: %+v, %v", result, err)
	}
	if result.Summary["repeat"] != 1 || result.Summary["high_login"] != 2 || result.Summary["high_repeat"] != 1 {
		t.Fatalf("同日多笔不应计入复购: %+v", result.Summary)
	}
	q.Page = math.MaxInt
	result, err = svc.Customers(t.Context(), q)
	if err != nil || result.Total != 2 || len(result.Items) != 0 {
		t.Fatalf("超出页数应返回空名单: %+v, %v", result, err)
	}
}

func TestCustomersInvalidQuery(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	for _, change := range []func(*contract.Query){
		func(q *contract.Query) { q.To = q.From },
		func(q *contract.Query) { q.To = q.From.AddDate(0, 0, 91) },
		func(q *contract.Query) { q.Page = 0 },
		func(q *contract.Query) { q.PageSize = 101 },
		func(q *contract.Query) { q.SortBy = "unknown" },
		func(q *contract.Query) { q.SortBy = "net_spend" },
		func(q *contract.Query) { q.SortOrder = "random" },
		func(q *contract.Query) { q.Segment = "invalid" },
		func(q *contract.Query) { q.Currency = "CNY/USD" },
	} {
		q := contract.Query{From: from, To: from.AddDate(0, 0, 30), Page: 1, PageSize: 20}
		change(&q)
		if _, err := NewService(customerTestStore{}).Customers(t.Context(), q); !errors.Is(err, contract.ErrInvalidQuery) {
			t.Fatalf("应拒绝查询 %+v, 实际错误 %v", q, err)
		}
	}
}
