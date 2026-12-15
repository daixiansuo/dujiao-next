package gormstore_test

import (
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/auditlog/contract"
	"github.com/dujiao-next/internal/modules/auditlog/domain"
	"github.com/dujiao-next/internal/modules/auditlog/infrastructure/gormstore"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 异常事件跨时区跳转时，起止时刻都应包含，且不能把相邻的无编号用户混入。
func TestUserLoginDetailRange(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.AutoMigrate(&domain.UserLoginLog{}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)
	to := from.Add(time.Second - time.Nanosecond)
	store := gormstore.NewUserLoginStore(db)
	for i, at := range []time.Time{from.Add(-1), from, from.Add(time.Millisecond), to, to.Add(1)} {
		email := "audit@example.test"
		if i == 2 {
			email = "other@example.test"
		}
		if err := store.Create(&domain.UserLoginLog{Email: email, Status: "failed", CreatedAt: at.In(time.FixedZone("CST", 8*3600))}); err != nil {
			t.Fatal(err)
		}
	}
	rows, total, err := store.ListAdmin(contract.UserLoginFilter{Page: 1, PageSize: 10, Email: "audit@example.test", CreatedFrom: &from, CreatedTo: &to})
	if err != nil || total != 2 || len(rows) != 2 || !rows[0].CreatedAt.Equal(to) || !rows[1].CreatedAt.Equal(from) {
		t.Fatalf("rows=%+v total=%d err=%v", rows, total, err)
	}
}
