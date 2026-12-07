package inbound

import (
	"context"
	"errors"
	"fmt"

	"github.com/hhy50/vnray/internal/rule"
)

// RuleEvaluator 按规则名判定目标，由服务端装配层注入。
type RuleEvaluator interface {
	Verdict(name, host string) (rule.Verdict, string)
}

// userPolicy 判定已解析用户的出站规则：规则名与启用状态都来自同一次 Resolve，
// 不再为每个连接回查用户表。
type userPolicy struct {
	rules  RuleEvaluator
	rule   string
	active bool
}

func (p userPolicy) check(ctx context.Context, host string) (bool, error) {
	if p.rules == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !p.active {
		return false, errors.New("user access unavailable")
	}
	verdict, name := p.rules.Verdict(p.rule, host)
	switch verdict {
	case rule.Reject:
		return false, fmt.Errorf("destination %s rejected by rule %s", host, name)
	case rule.Direct:
		return true, nil
	default:
		return false, nil
	}
}
