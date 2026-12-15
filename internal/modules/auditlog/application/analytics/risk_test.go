package analytics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/dujiao-next/internal/modules/auditlog/domain"
)

type riskTestStore struct {
	CustomerStore
	logs     []domain.UserLoginLog
	from, to time.Time
}

func (s *riskTestStore) RiskLogs(_ context.Context, from, to time.Time) ([]domain.UserLoginLog, error) {
	s.from, s.to = from, to
	return s.logs, nil
}

func riskQuery() contract.Query {
	from := time.Date(2026, 12, 9, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	return contract.Query{From: from, To: from.AddDate(0, 0, 7), Page: 1, PageSize: 20}
}

func riskFailure(t time.Time, email, ip string) domain.UserLoginLog {
	return domain.UserLoginLog{CreatedAt: t.UTC(), Status: "failed", FailReason: "invalid_credentials", Email: email, ClientIP: ip}
}

func runRiskQuery(t *testing.T, q contract.Query, logs []domain.UserLoginLog) contract.RiskResult {
	t.Helper()
	store := &riskTestStore{logs: logs}
	result, err := NewService(store).Risks(t.Context(), q)
	if err != nil || !store.from.Equal(q.From.AddDate(0, 0, -6)) || !store.to.Equal(q.To) {
		t.Fatalf("unexpected query: %v %+v", err, store)
	}
	return result
}

func TestRiskRollingMergeAndReview(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for i := range 12 {
		logs = append(logs, riskFailure(q.From.Add(time.Duration(i-4)*time.Minute), " A@EXAMPLE.ORG ", fmt.Sprintf("192.0.2.%d", i%4)))
	}
	for _, status := range []string{"pending", "success", "success"} {
		logs = append(logs, domain.UserLoginLog{Status: status, CreatedAt: q.From.Add(37 * time.Minute), Email: "a@example.org", UserID: 9})
	}
	result := runRiskQuery(t, q, logs)
	if result.Total != 3 || result.Summary.Reviews != 1 || result.Summary.Credentials != 8 || result.Events[0].Rule != "review" {
		t.Fatalf("wrong summary: %+v", result)
	}
	for _, event := range result.Events {
		if event.Failures != 12 || event.Value != "a@example.org" || !event.FirstAt.Equal(logs[0].CreatedAt) {
			t.Fatalf("wrong merged window: %+v", event)
		}
	}
	q.Segment = "email"
	rank := runRiskQuery(t, q, logs).Rankings[0]
	if rank.Failures != 8 || rank.Successes != 2 || rank.Peers != 4 || rank.FailureDays != 1 || len(rank.Rules) != 3 {
		t.Fatalf("wrong rank: %+v", rank)
	}
}

func TestRiskIsolateTargetsAndFailureClasses(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for i := range 10 {
		log := riskFailure(q.From, fmt.Sprintf("u%d@example.org", i%5), "192.0.2.1")
		logs = append(logs, log)
		for _, reason := range []string{"captcha_invalid", "captcha_verify_failed", "internal_error", "telegram_config_invalid", "google_config_invalid", "captcha_config_invalid", "user_disabled", "email_not_verified", "bad_request"} {
			log.FailReason = reason
			logs = append(logs, log)
		}
		logs = append(logs, riskFailure(q.From, " ", ""))
	}
	result := runRiskQuery(t, q, logs)
	if result.Summary != (contract.RiskSummary{Events: 3, Credentials: 20, Captcha: 10, System: 50, Account: 20, Other: 10}) {
		t.Fatalf("wrong classification: %+v", result)
	}
	q.Segment = "ip"
	rank := runRiskQuery(t, q, logs).Rankings[0]
	if rank.Failures != 20 || rank.Peers != 5 || !slices.Equal(rank.Rules, []string{"ip_burst", "many_emails", "captcha"}) {
		t.Fatalf("wrong ip rank: %+v", rank)
	}
	q.Segment = "email"
	q.Page = 2
	q.PageSize = 2
	result = runRiskQuery(t, q, logs)
	if result.Total != 5 || len(result.Rankings) != 2 || result.Rankings[0].Value != "u2@example.org" {
		t.Fatalf("unstable pages: %+v", result)
	}
	q.Page = 1
	q.Keyword = "U3@"
	if result = runRiskQuery(t, q, logs); result.Total != 1 || result.Summary.Events != 3 {
		t.Fatalf("filter changed global summary: %+v", result)
	}
	q.Page = math.MaxInt
	if result = runRiskQuery(t, q, logs); len(result.Rankings) != 0 {
		t.Fatalf("page overflow: %+v", result)
	}
}

func TestRiskPersistentCalendarDays(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for _, day := range []int{-6, -1, 0} {
		for i := range 4 {
			logs = append(logs, riskFailure(q.From.AddDate(0, 0, day).Add(time.Duration(i)*time.Hour), "a@example.org", "192.0.2.1"))
		}
	}
	result := runRiskQuery(t, q, logs)
	if result.Total != 2 || result.Summary.Credentials != 4 || result.Events[0].Rule != "persistent" || result.Events[0].Failures != 12 {
		t.Fatalf("wrong persistent events: %+v", result)
	}
	for i := 8; i < 12; i++ {
		logs[i].CreatedAt = logs[i].CreatedAt.AddDate(0, 0, 1)
	}
	if result = runRiskQuery(t, q, logs); result.Total != 0 {
		t.Fatalf("outside seven calendar days: %+v", result)
	}
}

func TestRiskTwoFactorAndSuccessBoundaries(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for _, id := range []uint{0, 12} {
		for i, reason := range []string{"invalid_totp_code", "invalid_recovery_code", "invalid_totp_code"} {
			logs = append(logs, domain.UserLoginLog{UserID: id, CreatedAt: q.From.Add(time.Duration(i) * 5 * time.Minute), Status: "failed", FailReason: reason})
		}
	}
	logs = append(logs, domain.UserLoginLog{UserID: 12, CreatedAt: q.From.Add(40*time.Minute + time.Nanosecond), Status: "success"})
	result := runRiskQuery(t, q, logs)
	if result.Total != 1 || result.Events[0].Value != "12" || result.Events[0].Rule != "two_factor" || result.Summary.TwoFactor != 6 {
		t.Fatalf("wrong 2FA result: %+v", result)
	}
	logs[len(logs)-1].CreatedAt = q.From.Add(40 * time.Minute)
	if result = runRiskQuery(t, q, logs); result.Summary.Reviews != 1 {
		t.Fatalf("review at 30 minutes: %+v", result)
	}
}

func TestRiskResetAfterSuccessAndExpiry(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for i := range 9 {
		log := riskFailure(q.From.Add(time.Duration(i)*time.Minute), "a@example.org", "")
		if i == 4 {
			log.Status = "success"
		}
		logs = append(logs, log)
	}
	logs = append(logs, riskFailure(q.From.Add(15*time.Minute+time.Nanosecond), "a@example.org", ""))
	if result := runRiskQuery(t, q, logs); result.Total != 0 {
		t.Fatalf("unrelated failures merged: %+v", result)
	}
}

func TestRiskBadQuery(t *testing.T) {
	q := riskQuery()
	q.Segment = "unknown"
	if _, err := NewService(nil).Risks(t.Context(), q); !errors.Is(err, contract.ErrInvalidQuery) {
		t.Fatal(err)
	}
}

func TestRiskSameSuccessCountsOnceAcrossFactors(t *testing.T) {
	q := riskQuery()
	var logs []domain.UserLoginLog
	for i := range 5 {
		logs = append(logs, riskFailure(q.From.Add(time.Duration(i)*time.Minute), "a@example.org", ""))
	}
	for i := range 3 {
		logs = append(logs, domain.UserLoginLog{UserID: 12, CreatedAt: q.From.Add(time.Duration(i+5) * time.Minute), Status: "failed", FailReason: "invalid_totp_code"})
	}
	logs = append(logs, domain.UserLoginLog{UserID: 12, Email: "a@example.org", CreatedAt: q.From.Add(9 * time.Minute), Status: "success"})
	result := runRiskQuery(t, q, logs)
	if result.Total != 3 || result.Summary.Reviews != 1 || result.Events[0].Rule != "review" || result.Events[0].Kind != "email" {
		t.Fatalf("same success counted more than once: %+v", result)
	}
}
