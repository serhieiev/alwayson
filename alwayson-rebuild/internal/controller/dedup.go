package controller

import (
	"container/list"
	"sync"
	"time"

	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
)

type LogOptions struct {
	SkipInfo bool
	Dedup    bool
	Window   time.Duration
	MaxKeys  int
}

// Count, resource version and Event UID can change across observations of
// the same condition. The affected object's identity belongs in the key.
type eventKey struct {
	typ, reason, note, reporter            string
	apiVersion, kind, namespace, name, uid string
}

func keyFor(e *eventsv1.Event) eventKey {
	ref := e.Regarding
	return eventKey{
		typ: e.Type, reason: e.Reason, note: e.Note, reporter: e.ReportingController,
		apiVersion: ref.APIVersion, kind: ref.Kind, namespace: ref.Namespace, name: ref.Name, uid: string(ref.UID),
	}
}

type repeatWindow struct {
	key         eventKey
	first, last time.Time
	latest      *eventsv1.Event // Informer objects are read-only.
	repeats     int
	level       zerolog.Level
}

type eventLog struct {
	log     zerolog.Logger
	options LogOptions
	now     func() time.Time

	mu      sync.Mutex
	active  map[eventKey]*repeatWindow
	byStart list.List // Oldest window first, also first to expire or be evicted.
}

func newEventLog(log zerolog.Logger, options LogOptions) *eventLog {
	return &eventLog{log: log, options: options, now: time.Now, active: make(map[eventKey]*repeatWindow)}
}

func (l *eventLog) observe(e *eventsv1.Event, operation string, initial bool) {
	level := zerolog.InfoLevel
	switch {
	case e.Type == "Warning":
		level = zerolog.WarnLevel
	case operation == "update":
		level = zerolog.DebugLevel
	case l.options.SkipInfo && e.Type == "Normal":
		return
	}
	if l.options.Dedup {
		l.mu.Lock()
		defer l.mu.Unlock()
		now := l.now()
		l.expireLocked(now)
		key := keyFor(e)
		if w := l.active[key]; w != nil {
			w.repeats++
			w.last = now
			w.latest = e
			return
		}
		if level < l.log.GetLevel() || level < zerolog.GlobalLevel() {
			return
		}
		if len(l.active) == l.options.MaxKeys {
			l.finishOldest()
		}
		w := &repeatWindow{key: key, first: now, last: now, latest: e, level: level}
		l.active[key] = w
		l.byStart.PushBack(w)
	}
	eventFields(l.log.WithLevel(level), e).Str("operation", operation).
		Bool("initial_list", initial).Msg("Kubernetes Event")
}

func (l *eventLog) expire(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(now)
}

func (l *eventLog) expireLocked(now time.Time) {
	for front := l.byStart.Front(); front != nil; front = l.byStart.Front() {
		if now.Sub(front.Value.(*repeatWindow).first) < l.options.Window {
			return
		}
		l.finishOldest()
	}
}

// Called after informer callbacks have stopped.
func (l *eventLog) flush() {
	for l.byStart.Len() > 0 {
		l.finishOldest()
	}
}

func (l *eventLog) finishOldest() {
	w := l.byStart.Remove(l.byStart.Front()).(*repeatWindow)
	delete(l.active, w.key)
	if w.repeats > 0 {
		eventFields(l.log.WithLevel(w.level), w.latest).Int("repeats", w.repeats).
			Time("first_seen", w.first).Time("last_seen", w.last).Msg("Event repeats")
	}
}
