package analytics

import "gorm.io/gorm"

// Store 只读取统计所需的投影，不修改账号、交易或审计记录。
type Store struct{ db *gorm.DB }

func NewStore(db *gorm.DB) *Store { return &Store{db: db} }
