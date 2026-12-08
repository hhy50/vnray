package store

import "time"

// UserTrafficModel 是 user_traffic 表的 GORM 模型：身份是 (protocol, user_key)，
// 只存累计字节，按轮增量累加。
type UserTrafficModel struct {
	Protocol  string    `gorm:"column:protocol;size:32;primaryKey"`
	Key       string    `gorm:"column:user_key;size:128;primaryKey"`
	Up        int64     `gorm:"column:up_bytes;not null"`
	Down      int64     `gorm:"column:down_bytes;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (UserTrafficModel) TableName() string { return "vn_user_traffic" }

// ClientTrafficModel 是 client_traffic 表的 GORM 模型：客户端名即主键。
type ClientTrafficModel struct {
	Key       string    `gorm:"column:client_key;size:255;primaryKey"`
	Up        int64     `gorm:"column:up_bytes;not null"`
	Down      int64     `gorm:"column:down_bytes;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (ClientTrafficModel) TableName() string { return "vn_client_traffic" }

// UserTraffic 是一条用户的累计流量：Up/Down 是历次转发字节的总和，只增不减。
type UserTraffic struct {
	Protocol  Protocol
	Key       string
	Up        int64
	Down      int64
	UpdatedAt time.Time
}

// ClientTraffic 是一条客户端的累计流量，语义同 UserTraffic。
type ClientTraffic struct {
	Key       string
	Up        int64
	Down      int64
	UpdatedAt time.Time
}

// UserTrafficDelta 是一条用户流量增量（字节）。
type UserTrafficDelta struct {
	Protocol Protocol
	Key      string
	Up       int64
	Down     int64
}

// ClientTrafficDelta 是一条客户端流量增量（字节）。
type ClientTrafficDelta struct {
	Key  string
	Up   int64
	Down int64
}

// PortMappingTrafficDelta 是一条端口映射流量增量（字节）。
type PortMappingTrafficDelta struct {
	ID   uint64
	Up   int64
	Down int64
}

// TrafficBatch 是一轮流量落库的全部增量，按维度分组。
type TrafficBatch struct {
	Users        []UserTrafficDelta
	Clients      []ClientTrafficDelta
	PortMappings []PortMappingTrafficDelta
}

// Empty 报告这批增量是否无事可写。
func (b TrafficBatch) Empty() bool {
	return len(b.Users) == 0 && len(b.Clients) == 0 && len(b.PortMappings) == 0
}
