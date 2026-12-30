package chat

import (
	"slices"
	"sync"

	"lathe/internal/events"
	"lathe/internal/store"
)

// searchTurn 只属于一次 run。同一问题重新生成时也会新建，旧流的迟到回调不能串轮。
type searchTurn struct {
	mu          sync.Mutex
	sessionID   string
	userSeq     int64
	emitter     Emitter
	records     []events.SearchRecord
	failedUsage store.ResponseCounters
	segment     int
	closed      bool
}

// 失败/截断也可能有已完成的供应商调用，重试撤回文字不应撤回这些次数。
func (t *searchTurn) observeFailedUsage(c store.ResponseCounters) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	add := func(total **int64, value *int64) {
		if value == nil {
			return
		}
		if *total == nil {
			*total = new(int64)
		}
		**total += *value
	}
	add(&t.failedUsage.WebSearchRequests, c.WebSearchRequests)
	add(&t.failedUsage.WebFetchRequests, c.WebFetchRequests)
	add(&t.failedUsage.ImageSearchRequests, c.ImageSearchRequests)
}

func (t *searchTurn) event(record events.SearchRecord) events.Search {
	return events.Search{SessionID: t.sessionID, UserSeq: t.userSeq, Search: record}
}

func (t *searchTurn) advanceSegment(count int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.segment += count
	t.mu.Unlock()
}

func (t *searchTurn) observe(record events.SearchRecord) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	i := slices.IndexFunc(t.records, func(r events.SearchRecord) bool { return r.ID == record.ID })
	if i < 0 {
		record.Segment = t.segment
		t.records = append(t.records, record)
	} else if t.records[i].Status == "running" && t.records[i].Revision < record.Revision {
		record.Segment = t.records[i].Segment
		t.records[i] = record
	} else {
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	t.emitter.Emit(events.NameAgentSearch, t.event(record))
}

func (t *searchTurn) snapshot() []events.Search {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var result []events.Search
	for _, r := range t.records {
		result = append(result, t.event(r))
	}
	return result
}

// 只收尾尚未结束的请求。已完成的检索不会因为之后的本地工具失败而变成失败。
func (t *searchTurn) finish(status string) []events.SearchRecord {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	if status != "retried" {
		t.closed = true
	}
	var updates []events.Search
	for i, r := range t.records {
		if r.Status == "running" {
			r.Status = status
			r.Codex = nil
			r.Revision++
			t.records[i] = r
			updates = append(updates, t.event(r))
		}
	}
	result := slices.Clone(t.records)
	t.mu.Unlock()
	for _, update := range updates {
		t.emitter.Emit(events.NameAgentSearch, update)
	}
	return result
}
