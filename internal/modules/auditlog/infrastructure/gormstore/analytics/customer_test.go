package analytics

import (
	"slices"
	"testing"
	"time"

	application "github.com/dujiao-next/internal/modules/auditlog/application/analytics"
	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestCustomerActivity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE users (id INTEGER, email TEXT, created_at DATETIME, deleted_at DATETIME)`)
	exec(`CREATE TABLE orders (user_id INTEGER, parent_id INTEGER, status TEXT, paid_at DATETIME, deleted_at DATETIME, currency TEXT, total_amount DECIMAL, refunded_amount DECIMAL)`)
	exec(`CREATE TABLE user_login_logs (user_id INTEGER, status TEXT, created_at DATETIME)`)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	to := from.AddDate(0, 0, 4)
	old := from.AddDate(0, -2, 0)
	exec(`INSERT INTO users VALUES (1,'a_b@example.test',?,NULL),(2,'acb@example.test',?,NULL),(3,'c@example.test',?,NULL),(4,'old@example.test',?,?),(5,'future@example.test',?,NULL)`, old, from, old, old, from, to)
	exec(`INSERT INTO orders VALUES (1,NULL,'paid',?,NULL,'CNY',1.02,0),
		(1,NULL,'partially_refunded',?,NULL,'CNY',10,0.03),
		(1,NULL,'delivered',?,NULL,'USD',12,0),
		(1,NULL,'completed',?,NULL,'USD',2,0),
		(3,NULL,'completed',?,NULL,'CNY',100,0),
		(3,NULL,'paid',?,NULL,'CNY',1,0)`, from.Add(-time.Nanosecond).UTC(), from.UTC(), from.Add(time.Hour), to.Add(-time.Nanosecond), old, from.AddDate(0, 0, -27))
	// 这些记录都不能增加购买人数、购买日或净额。
	exec(`INSERT INTO orders VALUES (2,1,'paid',?,NULL,'USD',10,0),(2,NULL,'paid',?,NULL,'USD',10,10),
		(2,NULL,'paid',NULL,NULL,'USD',10,0),(2,NULL,'canceled',?,NULL,'USD',10,0),
		(2,NULL,'paid',?,?,'USD',10,0),(0,NULL,'paid',?,NULL,'USD',10,0),
		(4,NULL,'paid',?,NULL,'USD',10,0),(2,NULL,'paid',?,NULL,'USD',10,0)`, from, from, from, from, from, from, from, to.UTC())
	exec(`INSERT INTO user_login_logs VALUES (1,'pending',?),(1,'failed',?),(1,'success',?),
		(2,'success',?),(2,'success',?),(2,'success',?),(2,'success',?),(0,'success',?),(4,'success',?)`, from, from, to, from.UTC(), from.Add(time.Hour), from.AddDate(0, 0, 1), from.AddDate(0, 0, 3), from, from)
	svc := application.NewService(NewStore(db))
	query := contract.Query{From: from, To: to, Page: 1, PageSize: 20}
	fetch := func(q contract.Query) contract.CustomerResult {
		t.Helper()
		result, err := svc.Customers(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := fetch(query)
	if result.Total != 3 || !slices.Equal(result.Currencies, []string{"CNY", "USD"}) {
		t.Fatalf("result = %+v", result)
	}
	for _, tag := range []string{"logged_in", "frequent", "buyer", "active_repeat", "unconverted", "dormant"} {
		if result.Summary[tag] != 1 {
			t.Fatalf("%s summary = %+v", tag, result.Summary)
		}
	}
	if !slices.Equal(result.Trend, []contract.CustomerTrend{{Date: "2026-12-01", Logins: 1, Buyers: 1, RepeatBuyers: 1}, {Date: "2026-12-02", Logins: 1}, {Date: "2026-12-03"}, {Date: "2026-12-04", Logins: 1, Buyers: 1, RepeatBuyers: 1}}) {
		t.Fatalf("trend = %+v", result.Trend)
	}
	first := result.Items[0]
	if first.UserID != 1 || first.TotalOrders != 4 || first.TotalDays != 3 || first.OrderCount != 3 || first.PurchaseDays != 2 || first.LoginCount != 0 || first.NetSpend["CNY"].String() != "10.99" || first.NetSpend["USD"].String() != "14.00" || *first.InactiveDays != 0 {
		t.Fatalf("buyer = %+v", first)
	}
	query.Segment = "unconverted"
	filtered := fetch(query)
	if filtered.Total != 1 || filtered.Items[0].LoginCount != 4 || filtered.Items[0].LoginDays != 3 || filtered.Items[0].InactiveDays != nil || filtered.Summary["buyer"] != 1 {
		t.Fatalf("filtered = %+v", filtered)
	}
	query.Segment = ""
	query.SortBy = "net_spend"
	query.Currency = "cny"
	query.PageSize = 1
	if top := fetch(query); top.Total != 3 || len(top.Items) != 1 || top.Items[0].UserID != 3 || *top.Items[0].InactiveDays != 30 {
		t.Fatalf("top = %+v", top)
	}
	query.Page = 2
	if next := fetch(query); next.Items[0].UserID != 1 {
		t.Fatalf("page 2 = %+v", next)
	}
	query.Keyword = " A_B "
	query.Page = 1
	if single := fetch(query); single.Total != 1 || single.Trend[0].Logins != 0 {
		t.Fatalf("keyword = %+v", single)
	}
}
