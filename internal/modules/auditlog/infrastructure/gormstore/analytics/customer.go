package analytics

import (
	"context"
	"strings"
	"time"

	"github.com/dujiao-next/internal/constants"
	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/dujiao-next/internal/persistence/gormutil"
	"github.com/dujiao-next/internal/shared/money"
)

// customerTime 将存储时刻转换为可按字典序比较的北京时间。SQLite 先截掉小数秒，
// 避免日期函数将午夜前最后一毫秒舍入到次日，同时保留原时区偏移。
func customerTime(dialect, column string) string {
	if dialect == "postgres" || dialect == "postgresql" {
		return "to_char(" + column + " AT TIME ZONE 'Asia/Shanghai', 'YYYY-MM-DD HH24:MI:SS')"
	}
	return "datetime(substr(" + column + ",1,19) || CASE WHEN substr(" + column + ",-6,1) IN ('+','-') THEN substr(" + column + ",-6) ELSE '' END, '+8 hours')"
}

// CustomerActivity 在数据库内按用户、日期聚合。先分开计算登录、消费和分币种净额，
// 避免多条登录与多笔订单相乘，也不把订单明细加载到应用层。
func (s *Store) CustomerActivity(ctx context.Context, q contract.Query) ([]contract.CustomerRow, []contract.CustomerTrend, error) {
	db := s.db.WithContext(ctx)
	dialect := gormutil.DialectName(db)
	from, to := q.From.Format(time.DateOnly), q.To.Format(time.DateOnly)
	// PostgreSQL 使用精确数值。SQLite 的 DECIMAL 可能以浮点数存储，按分求和避免累计误差。
	amount := "SUM(net)"
	if dialect == "sqlite" {
		amount = "SUM(CAST(round(net * 100) AS INTEGER)) / 100.0"
	}
	base := `WITH customers AS (
		SELECT id, email, ` + customerTime(dialect, "created_at") + ` AS registered_at
		FROM users WHERE deleted_at IS NULL AND id > 0`
	args := []any{}
	if q.Keyword != "" {
		base += ` AND (CAST(id AS TEXT) = ? OR lower(email) LIKE ? ESCAPE '!')`
		escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(q.Keyword))
		args = append(args, q.Keyword, "%"+escaped+"%")
	}
	base += `), purchases AS (
		SELECT user_id, upper(trim(currency)) AS currency, total_amount - refunded_amount AS net,
			` + customerTime(dialect, "paid_at") + ` AS purchased_at
		FROM orders JOIN customers ON customers.id = orders.user_id
		WHERE parent_id IS NULL AND deleted_at IS NULL AND paid_at IS NOT NULL
		AND status IN ? AND total_amount > refunded_amount
	), paid AS (
		SELECT *, substr(purchased_at,1,10) AS day FROM purchases WHERE purchased_at < ?
	), successes AS (
		SELECT user_id, ` + customerTime(dialect, "created_at") + ` AS logged_at
		FROM user_login_logs JOIN customers ON customers.id = user_login_logs.user_id WHERE status = ?
	), logins AS (
		SELECT *, substr(logged_at,1,10) AS day FROM successes WHERE logged_at < ?
	)`
	args = append(args, []string{constants.OrderStatusPaid, constants.OrderStatusFulfilling,
		constants.OrderStatusPartiallyDelivered, constants.OrderStatusDelivered, constants.OrderStatusCompleted,
		constants.OrderStatusPartiallyRefunded}, to, constants.LoginLogStatusSuccess, to)

	// 同一用户跨币种同日购买只算一天。金额另按币种分组，绝不混加。
	query := base + `, spending AS (
		SELECT user_id, currency, ` + amount + ` AS amount FROM paid GROUP BY user_id, currency
	), orders_by_user AS (
		SELECT user_id, COUNT(*) AS total_orders, COUNT(DISTINCT day) AS total_days,
			COUNT(CASE WHEN day >= ? THEN 1 END) AS order_count,
			COUNT(DISTINCT CASE WHEN day >= ? THEN day END) AS purchase_days,
			MAX(purchased_at) AS last_purchase FROM paid GROUP BY user_id
	), logins_by_user AS (
		SELECT user_id, COUNT(CASE WHEN day >= ? THEN 1 END) AS login_count,
			COUNT(DISTINCT CASE WHEN day >= ? THEN day END) AS login_days,
			MAX(logged_at) AS last_login FROM logins GROUP BY user_id
	)
	SELECT c.id AS user_id, c.email, c.registered_at, l.login_count, l.login_days, l.last_login,
		o.total_orders, o.total_days, o.order_count, o.purchase_days, o.last_purchase, s.currency, s.amount
	FROM customers c LEFT JOIN orders_by_user o ON o.user_id = c.id
	LEFT JOIN logins_by_user l ON l.user_id = c.id LEFT JOIN spending s ON s.user_id = c.id
	WHERE c.registered_at < ? ORDER BY c.id`
	var grouped []struct {
		contract.CustomerRow `gorm:"embedded"`
		Currency             string
		Amount               money.Amount
	}
	if err := db.Raw(query, append(args, from, from, from, from, to)...).Scan(&grouped).Error; err != nil {
		return nil, nil, err
	}
	customers := make([]contract.CustomerRow, 0, len(grouped))
	for _, row := range grouped {
		if len(customers) == 0 || customers[len(customers)-1].UserID != row.UserID {
			row.NetSpend = make(map[string]money.Amount)
			customers = append(customers, row.CustomerRow)
		}
		if row.Currency != "" {
			customers[len(customers)-1].NetSpend[row.Currency] = row.Amount
		}
	}

	// 复购日必须晚于首次有效购买日，包括所选周期之前的首次购买。
	var trend []contract.CustomerTrend
	err := db.Raw(base+`, first_purchase AS (
		SELECT user_id, MIN(day) AS first_day FROM paid GROUP BY user_id
	), daily AS (
		SELECT day, COUNT(DISTINCT user_id) AS logins, 0 AS buyers, 0 AS repeat_buyers
		FROM logins WHERE day >= ? GROUP BY day
		UNION ALL
		SELECT day, 0, COUNT(DISTINCT p.user_id), COUNT(DISTINCT CASE WHEN day > first_day THEN p.user_id END)
		FROM paid p JOIN first_purchase f ON f.user_id = p.user_id WHERE day >= ? GROUP BY day
	)
	SELECT day AS date, SUM(logins) AS logins, SUM(buyers) AS buyers, SUM(repeat_buyers) AS repeat_buyers
	FROM daily GROUP BY day`, append(args, from, from)...).Scan(&trend).Error
	return customers, trend, err
}
