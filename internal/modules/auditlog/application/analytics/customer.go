package analytics

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
)

type CustomerStore interface {
	CustomerActivity(context.Context, contract.Query) ([]contract.CustomerRow, []contract.CustomerTrend, error)
}

var customerCurrency = regexp.MustCompile(`^[A-Z0-9]{2,12}$`)

// Customers 使用同一套分层规则计算概览和名单。切换卡片仅筛选名单，保留概览和趋势作为参照。
func (s *Service) Customers(ctx context.Context, q contract.Query) (contract.CustomerResult, error) {
	q.Keyword = strings.TrimSpace(q.Keyword)
	q.Currency = strings.ToUpper(strings.TrimSpace(q.Currency))
	if q.SortBy == "" {
		q.SortBy = "last_purchase"
	}
	if !q.ValidRange() ||
		!slices.Contains([]string{"", "asc", "desc"}, q.SortOrder) ||
		!slices.Contains([]string{"user_id", "registered_at", "login_days", "login_count", "last_login", "purchase_days", "order_count", "total_orders", "net_spend", "last_purchase", "inactive_days"}, q.SortBy) ||
		!slices.Contains([]string{"", "logged_in", "frequent", "buyer", "active_repeat", "unconverted", "dormant", "new", "high_login", "paid", "repeat", "high_repeat"}, q.Segment) ||
		(q.Currency != "" && !customerCurrency.MatchString(q.Currency)) || (q.SortBy == "net_spend" && q.Currency == "") {
		return contract.CustomerResult{}, contract.ErrInvalidQuery
	}
	rows, daily, err := s.store.CustomerActivity(ctx, q)
	if err != nil {
		return contract.CustomerResult{}, err
	}
	result := contract.CustomerResult{
		Summary:    map[string]int{"logged_in": 0, "frequent": 0, "buyer": 0, "active_repeat": 0, "unconverted": 0, "dormant": 0},
		Currencies: []string{}, Items: []contract.CustomerRow{},
	}
	byDate := make(map[string]contract.CustomerTrend, len(daily))
	for _, day := range daily {
		byDate[day.Date] = day
	}
	for d := q.From; d.Before(q.To); d = d.AddDate(0, 0, 1) {
		date := d.Format(time.DateOnly)
		day := byDate[date]
		day.Date = date
		result.Trend = append(result.Trend, day)
	}
	currencies := make(map[string]bool)
	for i := range rows {
		row := &rows[i]
		for code := range row.NetSpend {
			if !currencies[code] {
				currencies[code] = true
				result.Currencies = append(result.Currencies, code)
			}
		}
		assignCustomerTags(row, q.To)
		for _, tag := range row.Tags {
			result.Summary[tag]++
		}
		if q.Segment == "" || slices.Contains(row.Tags, q.Segment) {
			result.Items = append(result.Items, *row)
		}
	}
	slices.Sort(result.Currencies)
	slices.SortFunc(result.Items, func(a, b contract.CustomerRow) int {
		order := compareCustomers(a, b, q)
		if q.SortOrder != "asc" {
			order = -order
		}
		return cmp.Or(order, cmp.Compare(a.UserID, b.UserID))
	})
	result.Total = len(result.Items)
	if q.Page-1 > result.Total/q.PageSize {
		result.Items = []contract.CustomerRow{}
	} else {
		start := (q.Page - 1) * q.PageSize
		result.Items = result.Items[start:min(start+q.PageSize, result.Total)]
	}
	return result, nil
}

// 新用户、沉睡天数以所选截止日为准。跨日复购按历史有效购买日判断，不受登录频率或排序币种影响。
func assignCustomerTags(row *contract.CustomerRow, to time.Time) {
	row.Tags = []string{}
	if row.RegisteredAt >= to.AddDate(0, 0, -7).Format(time.DateOnly) {
		row.Tags = append(row.Tags, "new")
	}
	if row.LoginDays > 0 {
		row.Tags = append(row.Tags, "logged_in")
	}
	if row.LoginDays >= 3 {
		row.Tags = append(row.Tags, "frequent")
		if row.TotalOrders == 0 {
			row.Tags = append(row.Tags, "unconverted")
		}
	}
	if row.LoginDays >= 7 {
		row.Tags = append(row.Tags, "high_login")
	}
	if row.TotalOrders > 0 {
		row.Tags = append(row.Tags, "paid")
		day, _, _ := strings.Cut(row.LastPurchase, " ")
		if last, err := time.ParseInLocation(time.DateOnly, day, to.Location()); err == nil {
			days := int(to.AddDate(0, 0, -1).Sub(last).Hours() / 24)
			row.InactiveDays = &days
		}
	}
	if row.OrderCount > 0 {
		row.Tags = append(row.Tags, "buyer")
	}
	if row.TotalDays >= 2 {
		row.Tags = append(row.Tags, "repeat")
		if row.OrderCount > 0 {
			row.Tags = append(row.Tags, "active_repeat")
		}
		if row.InactiveDays != nil && *row.InactiveDays >= 30 {
			row.Tags = append(row.Tags, "dormant")
		}
	}
	if row.PurchaseDays >= 3 {
		row.Tags = append(row.Tags, "high_repeat")
	}
}

func compareCustomers(a, b contract.CustomerRow, q contract.Query) int {
	switch q.SortBy {
	case "user_id":
		return cmp.Compare(a.UserID, b.UserID)
	case "registered_at":
		return cmp.Compare(a.RegisteredAt, b.RegisteredAt)
	case "login_days":
		return cmp.Compare(a.LoginDays, b.LoginDays)
	case "login_count":
		return cmp.Compare(a.LoginCount, b.LoginCount)
	case "last_login":
		return cmp.Compare(a.LastLogin, b.LastLogin)
	case "purchase_days":
		return cmp.Compare(a.PurchaseDays, b.PurchaseDays)
	case "order_count":
		return cmp.Compare(a.OrderCount, b.OrderCount)
	case "total_orders":
		return cmp.Compare(a.TotalOrders, b.TotalOrders)
	case "net_spend":
		return a.NetSpend[q.Currency].Cmp(b.NetSpend[q.Currency].Decimal)
	case "inactive_days":
		if a.InactiveDays == nil || b.InactiveDays == nil {
			return cmp.Compare(a.LastPurchase, b.LastPurchase)
		}
		return cmp.Compare(*a.InactiveDays, *b.InactiveDays)
	default:
		return cmp.Compare(a.LastPurchase, b.LastPurchase)
	}
}
