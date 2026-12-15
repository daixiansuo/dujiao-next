package analytics

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dujiao-next/internal/constants"
	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
	"github.com/dujiao-next/internal/modules/auditlog/domain"
)

type RiskStore interface {
	RiskLogs(ctx context.Context, from, to time.Time) ([]domain.UserLoginLog, error)
}

// Risks 按完整时间线识别线索后再筛选、分页，避免关键词或分页截断关联上下文。
func (s *Service) Risks(ctx context.Context, q contract.Query) (contract.RiskResult, error) {
	if q.Segment == "" {
		q.Segment = "events"
	}
	if q.SortBy == "" {
		q.SortBy = "failures"
		if q.Segment == "events" {
			q.SortBy = "last_at"
		}
	}
	if !slices.Contains([]string{"events", "ip", "email"}, q.Segment) ||
		!slices.Contains([]string{"failures", "last_at"}, q.SortBy) ||
		!slices.Contains([]string{"", "asc", "desc"}, q.SortOrder) ||
		!q.ValidRange() {
		return contract.RiskResult{}, contract.ErrInvalidQuery
	}
	// 首日也要能命中跨午夜的短窗口及连续七个自然日内的持续失败。
	logs, err := s.store.RiskLogs(ctx, q.From.AddDate(0, 0, -6), q.To)
	if err != nil {
		return contract.RiskResult{}, err
	}
	return analyzeRisks(logs, q), nil
}

type riskClass int

const (
	ignored riskClass = iota
	credential
	secondFactor
	captcha
	success
)

// 只有明确的凭据、二次验证及验证码输入错误参与核查。未知原因保守归入其他。
func classifyRisk(log *domain.UserLoginLog, summary *contract.RiskSummary) riskClass {
	if log.Status == constants.LoginLogStatusSuccess {
		return success
	}
	if log.Status != constants.LoginLogStatusFailed {
		return ignored
	}
	switch log.FailReason {
	case constants.LoginLogFailReasonInvalidCredentials:
		summary.Credentials++
		return credential
	case constants.LoginLogFailReasonInvalidTOTPCode, constants.LoginLogFailReasonInvalidRecoveryCode:
		summary.TwoFactor++
		return secondFactor
	case constants.LoginLogFailReasonCaptchaInvalid:
		summary.Captcha++
		return captcha
	case constants.LoginLogFailReasonCaptchaConfigInvalid, constants.LoginLogFailReasonCaptchaVerifyFailed,
		constants.LoginLogFailReasonGoogleConfig, constants.LoginLogFailReasonTelegramConfig, constants.LoginLogFailReasonInternalError:
		summary.System++
	case constants.LoginLogFailReasonEmailNotVerified, constants.LoginLogFailReasonUserDisabled:
		summary.Account++
	default:
		summary.Other++
	}
	return ignored
}

type attempt struct {
	index int
	at    time.Time
	day   int64
	class riskClass
	peer  string
}

func analyzeRisks(logs []domain.UserLoginLog, q contract.Query) contract.RiskResult {
	result := contract.RiskResult{Events: []contract.RiskEvent{}, Rankings: []contract.RiskRanking{}}
	groups := make(map[contract.RiskSubject][]attempt)
	for i := range logs {
		log := &logs[i]
		// 回看数据仅作为窗口上下文，不计入本期失败分类或排行。
		summary := &result.Summary
		if log.CreatedAt.Before(q.From) {
			summary = &contract.RiskSummary{}
		}
		class := classifyRisk(log, summary)
		if class == ignored {
			continue
		}
		day := int64(math.Floor(log.CreatedAt.Sub(q.From).Hours() / 24))
		email := strings.ToLower(strings.TrimSpace(log.Email))
		ip := strings.TrimSpace(log.ClientIP)
		add := func(kind, value, peer string) {
			if value == "" {
				return
			}
			key := contract.RiskSubject{Kind: kind, Value: value}
			groups[key] = append(groups[key], attempt{i, log.CreatedAt, day, class, peer})
		}
		add("email", email, ip)
		add("client_ip", ip, email)
		if log.UserID != 0 && (class == secondFactor || class == success) {
			add("user_id", strconv.FormatUint(uint64(log.UserID), 10), ip)
		}
	}
	keyword := strings.ToLower(strings.TrimSpace(q.Keyword))
	reviews := make(map[int]contract.RiskEvent)
	for subject, history := range groups {
		events, reviewed := riskEvents(subject, history, reviews)
		result.Summary.Events += len(events)
		if !strings.Contains(strings.ToLower(subject.Value), keyword) {
			continue
		}
		if q.Segment == "events" {
			result.Events = append(result.Events, events...)
		} else if (q.Segment == "ip" && subject.Kind == "client_ip") || (q.Segment == "email" && subject.Kind == "email") {
			if rank := riskRank(subject, history, events); rank.Failures > 0 {
				if reviewed {
					rank.Rules = append(rank.Rules, "review")
				}
				result.Rankings = append(result.Rankings, rank)
			}
		}
	}
	result.Summary.Reviews = len(reviews)
	result.Summary.Events += len(reviews)
	if q.Segment == "events" {
		for _, event := range reviews {
			if strings.Contains(strings.ToLower(event.Value), keyword) {
				result.Events = append(result.Events, event)
			}
		}
	}
	sortRiskPage(&result, q)
	return result
}

func riskRank(subject contract.RiskSubject, history []attempt, events []contract.RiskEvent) contract.RiskRanking {
	rank := contract.RiskRanking{RiskSubject: subject, Rules: []string{}}
	peers := make(map[string]bool)
	var lastDay int64 = -1
	for i, a := range history {
		if a.day < 0 {
			continue
		}
		if a.class == success {
			rank.Successes++
			rank.LastSuccess = &history[i].at
			continue
		}
		rank.Failures++
		rank.LastAt = a.at
		if a.day != lastDay {
			lastDay = a.day
			rank.FailureDays++
		}
		if a.peer != "" {
			peers[a.peer] = true
		}
	}
	rank.Peers = len(peers)
	for _, event := range events {
		if !slices.Contains(rank.Rules, event.Rule) {
			rank.Rules = append(rank.Rules, event.Rule)
		}
	}
	return rank
}

func sortRiskPage(result *contract.RiskResult, q contract.Query) {
	compare := func(a, b time.Time, x, y int) int {
		order := a.Compare(b)
		if q.SortBy == "failures" {
			order = cmp.Compare(x, y)
		}
		if q.SortOrder == "asc" {
			return order
		}
		return -order
	}
	// 为相同时间、相同次数提供确定的次序，避免翻页时重复或遗漏。
	if q.Segment == "events" {
		slices.SortFunc(result.Events, func(a, b contract.RiskEvent) int {
			return cmp.Or(compare(a.LastAt, b.LastAt, a.Failures, b.Failures), b.LastAt.Compare(a.LastAt),
				cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Value, b.Value), cmp.Compare(a.Rule, b.Rule), a.FirstAt.Compare(b.FirstAt))
		})
		result.Total = len(result.Events)
		result.Events = riskPage(result.Events, q)
	} else {
		slices.SortFunc(result.Rankings, func(a, b contract.RiskRanking) int {
			return cmp.Or(compare(a.LastAt, b.LastAt, a.Failures, b.Failures), b.LastAt.Compare(a.LastAt), cmp.Compare(a.Value, b.Value))
		})
		result.Total = len(result.Rankings)
		result.Rankings = riskPage(result.Rankings, q)
	}
}

func riskPage[T any](rows []T, q contract.Query) []T {
	if q.Page-1 > len(rows)/q.PageSize {
		return rows[:0]
	}
	start := (q.Page - 1) * q.PageSize
	return rows[start:min(start+q.PageSize, len(rows))]
}
