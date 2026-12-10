package reflection

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// Changes coalesces by ID. The wake signal is a hint; the map retains every
// changed issue, including arrivals during a running pass.
type Changes struct {
	mu   sync.Mutex
	ids  map[string]bool
	last time.Time
	wake chan struct{}
}

func NewChanges() *Changes { return &Changes{ids: make(map[string]bool), wake: make(chan struct{}, 1)} }

func (q *Changes) Notify(id string, raisedHigh bool) {
	q.mu.Lock()
	q.ids[id] = q.ids[id] || raisedHigh
	q.last = time.Now()
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// take returns the next eligible time, or removes a batch ready to review.
func (q *Changes) take(now, lastPass, retryAfter time.Time, c Config) (ids []string, due time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ids) == 0 {
		return
	}
	due = q.last.Add(c.IssueDebounce)
	bypass := false
	for _, raised := range q.ids {
		if raised && c.CriticalBypass {
			bypass = true
			break
		}
	}
	if gap := lastPass.Add(c.MinGap); !bypass && retryAfter.IsZero() && gap.After(due) {
		due = gap
	}
	if retryAfter.After(due) {
		due = retryAfter
	}
	if now.Before(due) {
		return
	}
	ids = slices.Sorted(maps.Keys(q.ids))
	clear(q.ids)
	return ids, time.Time{}
}
