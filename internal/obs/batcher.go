package obs

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/zeromicro/go-zero/core/logx"
)

// batcher 是调用信息的异步批量写入器：channel 缓冲 + 定时/定量 flush。
// channel 满时丢弃新记录并计数（ADR-0003：存储不得拖垮转发热路径）。
type batcher struct {
	ch            chan CallRecord
	flush         func([]CallRecord) error
	dropped       atomic.Int64
	flushFailures atomic.Int64
	lastFlushErr  atomic.Value // string
	done          chan struct{}
	stopped       atomic.Bool
}

func newBatcher(flush func([]CallRecord) error, capacity int) *batcher {
	b := &batcher{
		ch:    make(chan CallRecord, capacity),
		flush: flush,
		done:  make(chan struct{}),
	}
	go b.loop()
	return b
}

func (b *batcher) add(rec CallRecord) {
	if b.stopped.Load() {
		return
	}
	select {
	case b.ch <- rec:
	default:
		if n := b.dropped.Add(1); n%1000 == 1 {
			logx.Errorf("[obs] calls channel full, dropped %d records so far", n)
		}
	}
}

func (b *batcher) loop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	batch := make([]CallRecord, 0, 100)
	for {
		select {
		case rec := <-b.ch:
			batch = append(batch, rec)
			if len(batch) >= 100 {
				b.doFlush(batch)
				batch = batch[:0]
			}
		case <-ticker.C:
			if len(batch) > 0 {
				b.doFlush(batch)
				batch = batch[:0]
			}
		case <-b.done:
			// 关闭前尽量排空。
			for {
				select {
				case rec := <-b.ch:
					batch = append(batch, rec)
				default:
					if len(batch) > 0 {
						b.doFlush(batch)
					}
					return
				}
			}
		}
	}
}

func (b *batcher) doFlush(batch []CallRecord) {
	if err := b.flush(batch); err != nil {
		// A7：flush 失败可观测（计数 + 最近错误），供控制台状态页展示。
		b.flushFailures.Add(1)
		b.lastFlushErr.Store(err.Error())
		logx.Errorf("[obs] flush %d calls failed: %v", len(batch), err)
		return
	}
	// 评审 #3：恢复成功后清除陈旧错误，避免状态页长期误报。
	b.lastFlushErr.Store("")
}

func (b *batcher) close() {
	if b.stopped.CompareAndSwap(false, true) {
		close(b.done)
	}
}

// buildWhere 把查询条件编译为 WHERE 子句与参数（纯函数，便于单测）。
func buildWhere(q Query, isCalls bool) (string, []any) {
	var conds []string
	var args []any
	if !q.From.IsZero() {
		conds = append(conds, "created_at >= ?")
		args = append(args, q.From)
	}
	if !q.To.IsZero() {
		conds = append(conds, "created_at <= ?")
		args = append(args, q.To)
	}
	if q.Instance != "" {
		conds = append(conds, "instance = ?")
		args = append(args, q.Instance)
	}
	if q.Target != "" {
		conds = append(conds, "target LIKE ?")
		args = append(args, q.Target+"%")
	}
	switch q.Status {
	case "ok":
		conds = append(conds, "ok = 1")
	case "error":
		conds = append(conds, "ok = 0")
	}
	if isCalls && q.Plane != "" {
		conds = append(conds, "plane = ?")
		args = append(args, q.Plane)
	}
	if !isCalls && q.Action != "" {
		conds = append(conds, "action = ?")
		args = append(args, q.Action)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	return where, args
}

func normalizePage(q *Query) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 || q.PageSize > 200 {
		q.PageSize = 50
	}
}
