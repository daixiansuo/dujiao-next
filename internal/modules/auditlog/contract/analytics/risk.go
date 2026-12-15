package analytics

import "time"

// RiskResult 汇总始终按整个日期范围统计。关键词只筛选当前事件列表或排行。
type RiskResult struct {
	Summary  RiskSummary   `json:"summary"`
	Events   []RiskEvent   `json:"events"`
	Rankings []RiskRanking `json:"rankings"`
	Total    int           `json:"total"`
}

type RiskSummary struct {
	Events      int `json:"events"`
	Reviews     int `json:"reviews"`
	Credentials int `json:"credentials"`
	TwoFactor   int `json:"two_factor"`
	Captcha     int `json:"captcha"`
	System      int `json:"system"`
	Account     int `json:"account"`
	Other       int `json:"other"`
}

// RiskSubject 直接对应登录日志筛选字段。目标邮箱可能未注册。
type RiskSubject struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type RiskEvent struct {
	RiskSubject
	Rule     string    `json:"rule"`
	Failures int       `json:"failures"`
	FirstAt  time.Time `json:"first_at"`
	LastAt   time.Time `json:"last_at"`
}

type RiskRanking struct {
	RiskSubject
	Failures    int        `json:"failures"`
	Successes   int        `json:"successes"`
	FailureDays int        `json:"failure_days"`
	Peers       int        `json:"peers"`
	LastAt      time.Time  `json:"last_at"`
	LastSuccess *time.Time `json:"last_success"`
	Rules       []string   `json:"rules"`
}
