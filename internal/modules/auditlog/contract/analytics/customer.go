package analytics

import "github.com/dujiao-next/internal/shared/money"

// CustomerRow 代表一名注册用户。日期和时间按北京时间输出，金额按币种分列。
type CustomerRow struct {
	UserID       uint                    `json:"user_id"`
	Email        string                  `json:"email"`
	RegisteredAt string                  `json:"registered_at"`
	LoginDays    int                     `json:"login_days"`
	LoginCount   int                     `json:"login_count"`
	LastLogin    string                  `json:"last_login"`
	PurchaseDays int                     `json:"purchase_days"`
	OrderCount   int                     `json:"order_count"`
	TotalOrders  int                     `json:"total_orders"`
	TotalDays    int                     `json:"total_days"`
	LastPurchase string                  `json:"last_purchase"`
	InactiveDays *int                    `json:"inactive_days"`
	NetSpend     map[string]money.Amount `json:"net_spend" gorm:"-"`
	Tags         []string                `json:"tags" gorm:"-"`
}

type CustomerTrend struct {
	Date         string `json:"date"`
	Logins       int    `json:"logins"`
	Buyers       int    `json:"buyers"`
	RepeatBuyers int    `json:"repeat_buyers"`
}

type CustomerResult struct {
	Summary    map[string]int  `json:"summary"`
	Trend      []CustomerTrend `json:"trend"`
	Currencies []string        `json:"currencies"`
	Items      []CustomerRow   `json:"items"`
	Total      int             `json:"total"`
}
