package obs

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"

	"github.com/zeromicro/go-zero/core/logx"
)

const schema = `
CREATE TABLE IF NOT EXISTS calls (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  created_at DATETIME(3) NOT NULL,
  instance VARCHAR(128) NOT NULL,
  plane VARCHAR(16) NOT NULL,
  source_ip VARCHAR(64) NOT NULL DEFAULT '',
  session_id VARCHAR(64) NOT NULL DEFAULT '',
  target VARCHAR(512) NOT NULL DEFAULT '',
  duration_ms BIGINT NOT NULL DEFAULT 0,
  attempts INT NOT NULL DEFAULT 1,
  upstream_instance VARCHAR(128) NOT NULL DEFAULT '',
  ok TINYINT(1) NOT NULL DEFAULT 1,
  error TEXT,
  INDEX idx_calls_created_at (created_at),
  INDEX idx_calls_target (target),
  INDEX idx_calls_plane (plane)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS audits (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  created_at DATETIME(3) NOT NULL,
  instance VARCHAR(128) NOT NULL,
  source_ip VARCHAR(64) NOT NULL DEFAULT '',
  action VARCHAR(64) NOT NULL,
  target VARCHAR(512) NOT NULL DEFAULT '',
  detail TEXT,
  ok TINYINT(1) NOT NULL DEFAULT 1,
  error TEXT,
  INDEX idx_audits_created_at (created_at),
  INDEX idx_audits_action (action)
) ENGINE=InnoDB;
`

// MySQL 是基于 MySQL 的观测存储（ADR-0003：复用业务实例、独立库、启动自动建表）。
type MySQL struct {
	db      *sql.DB
	batcher *batcher
	stopGC  chan struct{}
}

// NewMySQL 打开连接并自动建表；retentionDays 为数据保留天数（每小时清理一次）。
func NewMySQL(dsn string, retentionDays int) (*MySQL, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("mysql ping: %w", err)
	}
	for _, stmt := range strings.Split(schema, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(stmt); err != nil {
			return nil, fmt.Errorf("auto-create table: %w", err)
		}
	}
	// 兼容已有 calls 表：新增重试次数字段；Duplicate column 表示已迁移。
	if _, err := db.Exec("ALTER TABLE calls ADD COLUMN attempts INT NOT NULL DEFAULT 1"); err != nil {
		var mysqlErr *mysqlDriver.MySQLError
		if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1060 {
			return nil, fmt.Errorf("migrate calls.attempts: %w", err)
		}
	}
	if _, err := db.Exec("ALTER TABLE calls ADD COLUMN upstream_instance VARCHAR(128) NOT NULL DEFAULT ''"); err != nil {
		var mysqlErr *mysqlDriver.MySQLError
		if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1060 {
			return nil, fmt.Errorf("migrate calls.upstream_instance: %w", err)
		}
	}
	m := &MySQL{db: db, stopGC: make(chan struct{})}
	m.batcher = newBatcher(m.flushCalls, 10000)
	if retentionDays > 0 {
		go m.cleanupLoop(retentionDays)
	}
	return m, nil
}

func (m *MySQL) flushCalls(batch []CallRecord) error {
	if len(batch) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString("INSERT INTO calls (created_at,instance,plane,source_ip,session_id,target,duration_ms,attempts,upstream_instance,ok,error) VALUES ")
	args := make([]any, 0, len(batch)*11)
	for i, rec := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?)")
		args = append(args, rec.CreatedAt, rec.Instance, rec.Plane, rec.SourceIP, rec.SessionID,
			rec.Target, rec.DurationMS, rec.Attempts, rec.UpstreamInstance, rec.OK, nullIfEmpty(rec.Error))
	}
	_, err := m.db.Exec(sb.String(), args...)
	return err
}

func (m *MySQL) RecordCall(rec CallRecord) {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}
	m.batcher.add(rec)
}

func (m *MySQL) Audit(rec AuditRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}
	_, err := m.db.Exec(
		"INSERT INTO audits (created_at,instance,source_ip,action,target,detail,ok,error) VALUES (?,?,?,?,?,?,?,?)",
		rec.CreatedAt, rec.Instance, rec.SourceIP, rec.Action, rec.Target,
		nullIfEmpty(rec.Detail), rec.OK, nullIfEmpty(rec.Error))
	return err
}

func (m *MySQL) DroppedCalls() int64 { return m.batcher.dropped.Load() }

func (m *MySQL) FlushHealth() (int64, string) {
	last, _ := m.batcher.lastFlushErr.Load().(string)
	return m.batcher.flushFailures.Load(), last
}

func (m *MySQL) QueryCalls(q Query) (Page[CallRecord], error) {
	normalizePage(&q)
	where, args := buildWhere(q, true)
	var total int64
	if err := m.db.QueryRow("SELECT COUNT(*) FROM calls"+where, args...).Scan(&total); err != nil {
		return Page[CallRecord]{}, err
	}
	rows, err := m.db.Query(
		"SELECT id,created_at,instance,plane,source_ip,session_id,target,duration_ms,attempts,upstream_instance,ok,COALESCE(error,'') FROM calls"+
			where+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
	if err != nil {
		return Page[CallRecord]{}, err
	}
	defer rows.Close()
	page := Page[CallRecord]{Total: total, Page: q.Page, PageSize: q.PageSize, Items: []CallRecord{}}
	for rows.Next() {
		var rec CallRecord
		var id int64
		if err := rows.Scan(&id, &rec.CreatedAt, &rec.Instance, &rec.Plane, &rec.SourceIP,
			&rec.SessionID, &rec.Target, &rec.DurationMS, &rec.Attempts, &rec.UpstreamInstance, &rec.OK, &rec.Error); err != nil {
			return page, err
		}
		page.Items = append(page.Items, rec)
	}
	return page, rows.Err()
}

func (m *MySQL) QueryAudits(q Query) (Page[AuditRecord], error) {
	normalizePage(&q)
	where, args := buildWhere(q, false)
	var total int64
	if err := m.db.QueryRow("SELECT COUNT(*) FROM audits"+where, args...).Scan(&total); err != nil {
		return Page[AuditRecord]{}, err
	}
	rows, err := m.db.Query(
		"SELECT id,created_at,instance,source_ip,action,target,COALESCE(detail,''),ok,COALESCE(error,'') FROM audits"+
			where+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
	if err != nil {
		return Page[AuditRecord]{}, err
	}
	defer rows.Close()
	page := Page[AuditRecord]{Total: total, Page: q.Page, PageSize: q.PageSize, Items: []AuditRecord{}}
	for rows.Next() {
		var rec AuditRecord
		var id int64
		if err := rows.Scan(&id, &rec.CreatedAt, &rec.Instance, &rec.SourceIP, &rec.Action,
			&rec.Target, &rec.Detail, &rec.OK, &rec.Error); err != nil {
			return page, err
		}
		page.Items = append(page.Items, rec)
	}
	return page, rows.Err()
}

func (m *MySQL) cleanupLoop(retentionDays int) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			cutoff := time.Now().AddDate(0, 0, -retentionDays)
			for _, table := range []string{"calls", "audits"} {
				if _, err := m.db.Exec("DELETE FROM "+table+" WHERE created_at < ?", cutoff); err != nil {
					logx.Errorf("[obs] cleanup %s failed: %v", table, err)
				}
			}
		case <-m.stopGC:
			return
		}
	}
}

func (m *MySQL) Close() error {
	m.batcher.close()
	close(m.stopGC)
	return m.db.Close()
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
