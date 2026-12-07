package inbound

import (
	"context"

	"github.com/hhy50/vnray/internal/access"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/store"
)

// resolveAccount 解析一次用户记录供整条连接复用。未注入绑定表或认证后记录已消失时
// 返回只带身份的占位值：零值状态即停用，规则判定按"未启用"处理，无限速/无规则时
// 保持原有放行行为。
func resolveAccount(bindings *access.Bindings, ctx context.Context, p store.Protocol, key, client string) store.UserBinding {
	if bindings != nil {
		if u, ok := bindings.LookupUser(ctx, p, key); ok {
			return u
		}
	}
	return store.UserBinding{Protocol: p, Key: key, Client: client}
}

// userLog 返回该用户的会话日志器：级别取用户配置里的 log_level（默认 info），
// 带上身份与管理台显示名。mask 非空时替换日志里的身份（ss 用掩码后的密码）。
func userLog(u store.UserBinding, mask string) *logging.Scoped {
	key := u.Key
	if mask != "" {
		key = mask
	}
	attrs := []any{"user", key}
	if u.Name != "" {
		attrs = append(attrs, "name", u.Name)
	}
	return logging.NewScoped(u.Config.LogLevel, attrs...)
}
