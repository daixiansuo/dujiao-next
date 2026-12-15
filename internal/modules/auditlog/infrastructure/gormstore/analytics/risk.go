package analytics

import (
	"context"
	"slices"
	"time"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/modules/auditlog/domain"
)

// RiskLogs 仅读取规则需要的字段。同一时间的日志按主键确定先后顺序。
func (s *Store) RiskLogs(ctx context.Context, from, to time.Time) ([]domain.UserLoginLog, error) {
	var logs []domain.UserLoginLog
	db := s.db.WithContext(ctx).Select("id, user_id, email, client_ip, status, fail_reason, created_at").
		Where("status IN ?", []string{constants.LoginLogStatusSuccess, constants.LoginLogStatusFailed})
	if db.Dialector.Name() != "sqlite" {
		err := db.Where("created_at >= ? AND created_at < ?", from, to).Order("created_at, id").Find(&logs).Error
		return logs, err
	}
	// SQLite 时间以带偏移量的文本保存。先按日期索引粗筛，再按实际时刻校准边界和顺序。
	start := from.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	end := to.UTC().AddDate(0, 0, 2).Format(time.DateOnly)
	if err := db.Where("created_at >= ? AND created_at < ?", start, end).Order("id").Find(&logs).Error; err != nil {
		return nil, err
	}
	logs = slices.DeleteFunc(logs, func(log domain.UserLoginLog) bool {
		return log.CreatedAt.Before(from) || !log.CreatedAt.Before(to)
	})
	slices.SortStableFunc(logs, func(a, b domain.UserLoginLog) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return logs, nil
}
