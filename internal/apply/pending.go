// Package apply 维护 /apply# 工单功能的待确认状态与结果渲染。
package apply

import (
	"sync"
	"time"
)

// Pending 是一条「已检测、待二次执行提交」的状态快照。
type Pending struct {
	RawQuery   string // 指纹 key：客户端发来的原始 COM_QUERY 全文（含 /apply# 前缀，逐字）
	SourceID   string // 检测时解析出的数据源 ID（快照，提交时不再重解析）
	SourceName string
	Database   string // 检测时的目标库
	Type       int    // 0=DDL 1=DML（与 Yearning lib.DDL/lib.DML 一致）
	Desc       string // 工单描述
	SQL        string // 前缀之后的 SQL 文本（逐字保留）
	CreatedAt  time.Time
}

// PendingStore 是连接级的待确认表：TTL 惰性过期 + 容量上限（最旧淘汰）。
type PendingStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	max   int
	items map[string]*Pending
}

func NewPendingStore(ttl time.Duration, max int) *PendingStore {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if max <= 0 {
		max = 16
	}
	return &PendingStore{ttl: ttl, max: max, items: make(map[string]*Pending)}
}

// Get 按原始 query 全文取待确认状态，过期条目顺带清除。命中不续期。
func (s *PendingStore) Get(rawQuery string) (*Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.items[rawQuery]
	if !ok {
		return nil, false
	}
	if time.Since(p.CreatedAt) > s.ttl {
		delete(s.items, rawQuery)
		return nil, false
	}
	return p, true
}

// Put 存入待确认状态；容量满时淘汰最旧条目。
func (s *PendingStore) Put(p *Pending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	if len(s.items) >= s.max {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, v := range s.items {
			if first || v.CreatedAt.Before(oldest) {
				oldestKey, oldest, first = k, v.CreatedAt, false
			}
		}
		delete(s.items, oldestKey)
	}
	p.CreatedAt = time.Now()
	s.items[p.RawQuery] = p
}

// Delete 移除待确认状态（提交成功后调用）。
func (s *PendingStore) Delete(rawQuery string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, rawQuery)
}

// Len 返回当前条目数（测试用）。
func (s *PendingStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// sweep 清理过期条目（调用方需持锁）。
func (s *PendingStore) sweep() {
	now := time.Now()
	for k, v := range s.items {
		if now.Sub(v.CreatedAt) > s.ttl {
			delete(s.items, k)
		}
	}
}
