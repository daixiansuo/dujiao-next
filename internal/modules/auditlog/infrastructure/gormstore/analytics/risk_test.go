package analytics

import (
	"testing"
	"time"

	"github.com/dujiao-next/internal/modules/auditlog/domain"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestRiskLogsTimeZonesOrderAndProjection(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err = db.AutoMigrate(&domain.UserLoginLog{}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 15, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	to := from.AddDate(0, 0, 1)
	logs := []domain.UserLoginLog{
		{Status: "success", CreatedAt: to.UTC()},
		{Status: "failed", CreatedAt: from.Add(time.Hour), FailReason: "invalid_credentials", Email: "a@example.org", ClientIP: "192.0.2.1", UserAgent: "ignored"},
		{Status: "success", UserID: 9, CreatedAt: from.UTC()},
		{Status: "pending", CreatedAt: from},
		{Status: "failed", CreatedAt: from.Add(-time.Nanosecond)},
		{Status: "success", CreatedAt: from.Add(time.Hour).UTC()},
	}
	if err = db.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(db).RiskLogs(t.Context(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].UserID != 9 || got[1].ID != logs[1].ID || got[2].ID != logs[5].ID || got[1].UserAgent != "" || got[1].ClientIP == "" || got[1].Email == "" || got[1].FailReason == "" {
		t.Fatalf("unexpected records: %+v", got)
	}
}
