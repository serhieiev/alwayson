// Package max schedules one-shot cluster reports owned by a single AX actor.
package max

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Owner comes from the runtime, never from model-supplied tool arguments.
type Owner struct {
	Atespace string `json:"atespace"`
	Task     string `json:"task"`
	TaskUID  string `json:"taskUID"`
	ActorUID string `json:"actorUID"`
}

type Phase string

const (
	Pending      Phase = "Pending"
	Running      Phase = "Running"
	RetryPending Phase = "RetryPending"
	Succeeded    Phase = "Succeeded"
	Failed       Phase = "Failed"
	Cancelled    Phase = "Cancelled"
)

// Request is immutable. The caller must reuse ID when retrying one submission.
type Request struct {
	ID          string    `json:"id"`
	Owner       Owner     `json:"owner"`
	RequestedAt time.Time `json:"requestedAt"`
	DueAt       time.Time `json:"dueAt"`
}

type Work struct {
	Request
	Version       uint64    `json:"version"`
	Phase         Phase     `json:"phase"`
	Attempts      int       `json:"attempts"`
	StartedAt     time.Time `json:"startedAt,omitzero"`
	LastAttemptAt time.Time `json:"lastAttemptAt,omitzero"`
	RetryAt       time.Time `json:"retryAt,omitzero"`
	LeaseUntil    time.Time `json:"leaseUntil,omitzero"`
	CompletedAt   time.Time `json:"completedAt,omitzero"`
	ReportRef     string    `json:"reportRef,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

var (
	ErrNotFound = errors.New("max: work not found")
	ErrConflict = errors.New("max: work changed")
	ErrOwner    = errors.New("max: work belongs to another task or actor")
)

// Store returns independent snapshots. Save creates only at version zero,
// otherwise it must atomically match the version and preserve the request.
// The returned record includes the new version. IDs must not be recycled.
type Store interface {
	List(context.Context) ([]Work, error)
	Load(context.Context, string) (Work, error)
	Save(context.Context, Work) (Work, error)
}

// MemoryStore is a process-local Store for development. Its zero value is usable.
type MemoryStore struct {
	mu   sync.Mutex
	work map[string]Work
}

func (s *MemoryStore) List(ctx context.Context) ([]Work, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]Work, 0, len(s.work))
	for _, w := range s.work {
		out = append(out, w)
	}
	return out, nil
}

func (s *MemoryStore) Load(ctx context.Context, id string) (Work, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Work{}, err
	}
	w, ok := s.work[id]
	if !ok {
		return Work{}, ErrNotFound
	}
	return w, nil
}

func (s *MemoryStore) Save(ctx context.Context, w Work) (Work, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Work{}, err
	}
	old, exists := s.work[w.ID]
	if w.Version != old.Version || (exists && w.Request != old.Request) {
		return Work{}, ErrConflict
	}
	if s.work == nil {
		s.work = make(map[string]Work)
	}
	w.Version++
	s.work[w.ID] = w
	return w, nil
}
