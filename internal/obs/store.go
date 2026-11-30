// Package obs 提供控制台所需的观测数据存储：调用信息（calls，异步批量）
// 与审计（audits，同步）。见 docs/adr/0003-console-embedded-spa-mysql.md。
package obs

import (
	"time"
)

// CallRecord 是一次经过网关的调用记录（MCP 工具调用或常规 API 转发）。
type CallRecord struct {
	CreatedAt        time.Time
	Instance         string
	Plane            string // mcp | api
	SourceIP         string
	SessionID        string
	Target           string // 工具全名或请求路径
	DurationMS       int64
	OK               bool
	Error            string
	Attempts         int    // 转发尝试次数；0 表示未选择到实例，1 表示未重试
	UpstreamInstance string // MCP 上游实例 ID；常规 API 为选中的 host:port
}

// AuditRecord 是一条管理操作审计。
type AuditRecord struct {
	CreatedAt time.Time
	Instance  string
	SourceIP  string
	Action    string // register | deregister | heartbeat_recover | routes_reload | session_kick
	Target    string
	Detail    string
	OK        bool
	Error     string
}

// Query 是通用的分页/过滤查询参数。
type Query struct {
	Page     int
	PageSize int
	From     time.Time
	To       time.Time
	Plane    string // calls 专用
	Target   string // 前缀匹配
	Action   string // audits 专用
	Instance string
	Status   string // ok | error
}

// Page 是通用分页结果。
type Page[T any] struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
	Items    []T   `json:"items"`
}

// Store 是观测存储抽象。RecordCall 永不阻塞转发热路径（满则丢新并计数）。
type Store interface {
	RecordCall(rec CallRecord)
	Audit(rec AuditRecord) error
	QueryCalls(q Query) (Page[CallRecord], error)
	QueryAudits(q Query) (Page[AuditRecord], error)
	DroppedCalls() int64
	// FlushHealth 返回异步写入失败次数与最近一次错误（A7）。
	FlushHealth() (failures int64, lastError string)
	Close() error
}

// Nop 是未配置 MySQL 时的空实现：采集静默丢弃，查询返回错误由上层转 503。
type Nop struct{}

func (Nop) RecordCall(CallRecord)        {}
func (Nop) Audit(AuditRecord) error      { return nil }
func (Nop) DroppedCalls() int64          { return 0 }
func (Nop) FlushHealth() (int64, string) { return 0, "" }
func (Nop) Close() error                 { return nil }
func (Nop) QueryCalls(Query) (Page[CallRecord], error) {
	return Page[CallRecord]{}, ErrNoStorage
}
func (Nop) QueryAudits(Query) (Page[AuditRecord], error) {
	return Page[AuditRecord]{}, ErrNoStorage
}

// ErrNoStorage 表示未配置观测存储。
var ErrNoStorage = errString("observability storage not configured (mysqlDSN empty)")

type errString string

func (e errString) Error() string { return string(e) }
