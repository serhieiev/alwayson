package issue

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"alwayson-rebuild/internal/xray"
)

type Key struct {
	ServiceQN, Reason, Kind, Namespace, Object, ObjectUID string
}

type Observation struct {
	Name, UID, Revision, Note string
	Count                     int32
}

type Issue struct {
	ID, Status          string
	Starting, Severity  Severity
	Events              []Observation
	Verdict, Fallback   string
	Probability         float64
	PendingReflection   bool
	Service             xray.Service
	LastSeen, ChangedAt time.Time
}

type Record struct {
	Key
	Issue
}

type Store struct {
	mu     sync.RWMutex
	issues map[Key]Issue
	// Set before starting the analyzer. The callback runs after the store unlocks.
	OnChange func(id string, raisedHigh bool)
}

// The worker gets a value copy so a slow decision never holds the store lock.
func (s *Store) OpenOrAppend(key Key, ev Observation, starting Severity, svc xray.Service) (Issue, bool) {
	s.mu.Lock()
	if s.issues == nil {
		s.issues = make(map[Key]Issue)
	}
	i, exists := s.issues[key]
	if !exists {
		i = Issue{ID: fmt.Sprintf("iss-%d", len(s.issues)+1), Status: "open", Starting: starting, Severity: starting, Service: svc}
	}
	i.Events = append(i.Events, ev)
	i.LastSeen = time.Now().UTC()
	if !exists {
		i.ChangedAt = i.LastSeen
	}
	s.issues[key] = i
	s.mu.Unlock()
	if !exists && s.OnChange != nil {
		s.OnChange(i.ID, Rank(i.Severity) >= Rank(Warning))
	}
	return i, !exists
}

// Only the analyzer worker writes. Publish the decision as one update.
func (s *Store) SaveDecision(key Key, i Issue) {
	s.mu.Lock()
	old := s.issues[key]
	changed := old.Status != i.Status || old.Severity != i.Severity
	i.ChangedAt = old.ChangedAt
	if changed {
		i.ChangedAt = time.Now().UTC()
	}
	s.issues[key] = i
	s.mu.Unlock()
	if changed && s.OnChange != nil {
		s.OnChange(i.ID, i.Status == "open" && Rank(i.Severity) >= Rank(Warning) && (old.Status != "open" || Rank(i.Severity) > Rank(old.Severity)))
	}
}

func (s *Store) List() []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows := make([]Record, 0, len(s.issues))
	for k, i := range s.issues {
		i.Events = slices.Clone(i.Events)
		rows = append(rows, Record{k, i})
	}
	return rows
}
