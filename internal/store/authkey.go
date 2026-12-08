package store

import (
	"fmt"
	"strings"
	"time"
)

// AuthKey 是一条接入密钥，Scope 支持全部、分组或精确客户端名。
type AuthKey struct {
	ID        uint64
	Key       string
	Scope     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// AuthKeyModel 是 auth_keys 表的 GORM 模型：auth_key（共享密钥）唯一，scope 是范围 key。
type AuthKeyModel struct {
	ID        uint64    `gorm:"column:id;primaryKey;autoIncrement"`
	Key       string    `gorm:"column:auth_key;size:255;not null;uniqueIndex"`
	Scope     string    `gorm:"column:scope;size:255;not null"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (AuthKeyModel) TableName() string { return "vn_auth_keys" }

func (m AuthKeyModel) toAuthKey() AuthKey {
	return AuthKey{ID: m.ID, Key: m.Key, Scope: m.Scope, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}
}

// ValidateAuthScope 校验范围的三种合法形态："*"、"group:*" 或 "group:name"。
func ValidateAuthScope(scope string) error {
	if scope == "*" {
		return nil
	}
	group, name, found := strings.Cut(scope, ":")
	if !found || group == "" || name == "" || strings.Contains(group, "*") ||
		strings.Contains(name, ":") || (name != "*" && strings.Contains(name, "*")) {
		return fmt.Errorf(`store: auth scope must be "*", "group:*" or "group:name", got %q`, scope)
	}
	return nil
}

// ScopeMatches 报告范围是否覆盖一个合法的 group:name 客户端名。
func ScopeMatches(scope, name string) bool {
	group, client, found := strings.Cut(name, ":")
	if !found || group == "" || client == "" || strings.Contains(name, "*") || strings.Contains(client, ":") {
		return false
	}
	return scope == "*" || scope == group+":*" || scope == name
}
