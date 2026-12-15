package analytics

import (
	"time"

	contract "github.com/dujiao-next/internal/modules/auditlog/contract/analytics"
)

type riskRule struct {
	name                     string
	class                    riskClass
	minutes, failures, peers int
	consecutive              bool
}

var subjectRules = map[string][]riskRule{
	"email": {
		{name: "email_burst", class: credential, minutes: 10, failures: 5, consecutive: true},
		{name: "many_ips", class: credential, minutes: 30, failures: 8, peers: 4},
		{name: "persistent", class: credential, failures: 10},
	},
	"client_ip": {
		{name: "ip_burst", class: credential, minutes: 10, failures: 10},
		{name: "many_emails", class: credential, minutes: 10, failures: 5, peers: 5},
		{name: "persistent", class: credential, failures: 10},
		{name: "captcha", class: captcha, minutes: 10, failures: 10},
	},
	"user_id": {{name: "two_factor", class: secondFactor, minutes: 10, failures: 3, consecutive: true}},
}

// 每个对象只扫描固定数量的规则。每条失败最多入窗、出窗一次，避免对每条日志回扫历史。
func riskEvents(subject contract.RiskSubject, history []attempt, reviews map[int]contract.RiskEvent) ([]contract.RiskEvent, bool) {
	var events []contract.RiskEvent
	reviewed := false
	for _, rule := range subjectRules[subject.Kind] {
		if len(history) < rule.failures {
			continue
		}
		window := make([]attempt, 0)
		peers := make(map[string]int)
		days := make(map[int64]int)
		var recent contract.RiskEvent
		var left, mergedStart, mergedEnd int
		for _, current := range history {
			if current.class == success {
				// 仅关联相同账号的首次成功。共享出口的成功不能归到任一失败账号。
				if !recent.LastAt.IsZero() && current.day >= 0 && current.at.Sub(recent.LastAt) <= 30*time.Minute {
					reviewed = true
					// 同一次成功可能同时关联凭据和二次验证失败。保留证据起点最早的窗口。
					previous, ok := reviews[current.index]
					if !ok || recent.FirstAt.Before(previous.FirstAt) || (recent.FirstAt.Equal(previous.FirstAt) && subject.Kind < previous.Kind) {
						recent.Rule = "review"
						recent.LastAt = current.at
						reviews[current.index] = recent
					}
				}
				recent = contract.RiskEvent{}
				if rule.consecutive {
					left = len(window)
				}
				continue
			}
			if current.class != rule.class {
				continue
			}
			window = append(window, current)
			if rule.peers > 0 && current.peer != "" {
				peers[current.peer]++
			}
			if rule.name == "persistent" {
				days[current.day]++
			}
			for rule.expired(window[left], current) {
				old := window[left]
				left++
				if rule.peers > 0 && old.peer != "" {
					decrementPeer(peers, old.peer)
				}
				if rule.name == "persistent" {
					decrementPeer(days, old.day)
				}
			}
			if len(window)-left < rule.failures || len(peers) < rule.peers || (rule.name == "persistent" && len(days) < 3) {
				continue
			}
			event := contract.RiskEvent{RiskSubject: subject, Rule: rule.name, FirstAt: window[left].at, LastAt: current.at, Failures: len(window) - left}
			if subject.Kind != "client_ip" && rule.name != "persistent" {
				recent = event
			}
			if current.day < 0 {
				continue
			}
			// 同一对象同一规则的重叠窗口合并，按覆盖的日志序号去重计数。
			if left < mergedEnd {
				last := &events[len(events)-1]
				last.LastAt = current.at
				last.Failures = len(window) - mergedStart
			} else {
				mergedStart = left
				events = append(events, event)
			}
			mergedEnd = len(window)
		}
	}
	return events, reviewed
}

func (rule riskRule) expired(old, current attempt) bool {
	if rule.name == "persistent" {
		return current.day-old.day >= 7
	}
	return current.at.Sub(old.at) > time.Duration(rule.minutes)*time.Minute
}

func decrementPeer[K comparable](counts map[K]int, key K) {
	counts[key]--
	if counts[key] == 0 {
		delete(counts, key)
	}
}
