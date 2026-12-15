package gormstore

import (
	"time"

	"github.com/dujiao-next/internal/modules/auditlog/contract"
	"github.com/dujiao-next/internal/modules/auditlog/domain"
	"github.com/dujiao-next/internal/persistence/gormutil"

	"gorm.io/gorm"
)

// UserLoginStore GORM 用户登录日志存储。
type UserLoginStore struct {
	db *gorm.DB
}

func NewUserLoginStore(db *gorm.DB) *UserLoginStore {
	return &UserLoginStore{db: db}
}

// Create 创建登录日志
func (r *UserLoginStore) Create(log *domain.UserLoginLog) error {
	if log == nil {
		return nil
	}
	return r.db.Create(log).Error
}

// ListAdmin 管理端查询登录日志
func (r *UserLoginStore) ListAdmin(filter contract.UserLoginFilter) ([]domain.UserLoginLog, int64, error) {
	query := r.db.Model(&domain.UserLoginLog{})
	if filter.UserID != 0 {
		query = query.Where("user_id = ?", filter.UserID)
	}
	if filter.Email != "" {
		query = query.Where("email = ?", filter.Email)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.FailReason != "" {
		query = query.Where("fail_reason = ?", filter.FailReason)
	}
	if filter.ClientIP != "" {
		query = query.Where("client_ip = ?", filter.ClientIP)
	}
	if query.Dialector.Name() == "sqlite" {
		// SQLite 存储带偏移量的文本。先按日期索引粗筛，再分开转换整秒和小数，
		// 保证 UTC 与本地时间可比较，且不把午夜前最后一毫秒舍入到次日。
		const timestamp = `datetime(substr(created_at, 1, 19) ||
			CASE WHEN substr(created_at, -6, 1) IN ('+', '-') THEN substr(created_at, -6) ELSE '' END)
			|| '.' || substr(CASE
				WHEN substr(created_at, 20, 1) <> '.' THEN ''
				WHEN substr(created_at, -6, 1) IN ('+', '-') THEN substr(created_at, 21, length(created_at) - 26)
				ELSE rtrim(substr(created_at, 21), 'Z')
			END || '000000000', 1, 9)`
		const layout = "2006-01-02 15:04:05.000000000"
		if filter.CreatedFrom != nil {
			from := filter.CreatedFrom.UTC()
			query = query.Where("created_at >= ? AND "+timestamp+" >= ?", from.AddDate(0, 0, -1).Format(time.DateOnly), from.Format(layout))
		}
		if filter.CreatedTo != nil {
			to := filter.CreatedTo.UTC()
			query = query.Where("created_at < ? AND "+timestamp+" <= ?", to.AddDate(0, 0, 2).Format(time.DateOnly), to.Format(layout))
		}
	} else {
		if filter.CreatedFrom != nil {
			query = query.Where("created_at >= ?", *filter.CreatedFrom)
		}
		if filter.CreatedTo != nil {
			query = query.Where("created_at <= ?", *filter.CreatedTo)
		}
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	query = gormutil.ApplyPagination(query, filter.Page, filter.PageSize)

	logs := make([]domain.UserLoginLog, 0)
	if err := query.Order("id desc").Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	return logs, total, nil
}

// ListByUser 用户侧查询自己的登录日志
func (r *UserLoginStore) ListByUser(userID uint, page, pageSize int) ([]domain.UserLoginLog, int64, error) {
	query := r.db.Model(&domain.UserLoginLog{}).Where("user_id = ?", userID)

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	if offset < 0 {
		offset = 0
	}

	logs := make([]domain.UserLoginLog, 0)
	if err := query.Order("id desc").Limit(pageSize).Offset(offset).Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	return logs, total, nil
}

var _ contract.UserLoginRepository = (*UserLoginStore)(nil)
