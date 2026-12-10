package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"alwayson-rebuild/internal/xray"
	"github.com/rs/zerolog"
)

// A controller owns the usage notes for its workspace in the selected X-Ray session store.
type journal struct {
	tracker *Tracker
	caller  xray.ToolCaller
	server  string
	loaded  map[key]bool
	log     zerolog.Logger
}

func (j *journal) notes(ctx context.Context, k key) ([]xray.Service, error) {
	id := j.id(k)
	notes, err := xray.Notes(ctx, j.caller, j.server, id, "memory_key="+id, 100)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		if n.Attrs["memory_key"] != id || n.Attrs["type"] != "usage" || n.Attrs["workspace"] != j.tracker.workspace || n.Attrs["model"] != k.Model || n.Attrs["date"] != k.Date {
			return nil, fmt.Errorf("unexpected X-Ray usage record for %s", id)
		}
	}
	return notes, nil
}
func (j *journal) id(k key) string {
	return "usage:" + j.tracker.workspace + ":" + k.Date + ":" + k.Model
}

func (j *journal) sync(ctx context.Context) error {
	t := j.tracker
	// Include unflushed previous days during rollover. Only this worker accesses loaded.
	t.mu.Lock()
	today := t.clock().Format(time.DateOnly)
	keys := map[key]bool{}
	for k := range t.dirty {
		keys[k] = true
	}
	for m := range t.limits {
		k := key{m, today}
		if !j.loaded[k] {
			keys[k] = true
		}
	}
	t.mu.Unlock()
	for k := range keys {
		notes, err := j.notes(ctx, k)
		if err != nil {
			return err
		}
		if !j.loaded[k] {
			var baseline Counts
			if len(notes) > 0 {
				// Replacement notes are written before obsolete copies are removed. Load just the newest.
				if err := json.Unmarshal([]byte(notes[0].Content), &baseline); err != nil {
					return fmt.Errorf("decode usage note %s: %w", j.id(k), err)
				}
			}
			t.mu.Lock()
			v := t.days[k]
			v.add(baseline)
			t.days[k] = v
			t.mu.Unlock()
			j.loaded[k] = true
		}
		t.mu.Lock()
		value, dirty := t.days[k], t.dirty[k]
		t.mu.Unlock()
		if !dirty && len(notes) <= 1 {
			continue
		}
		body, err := json.Marshal(value)
		if err != nil {
			return err
		}
		obsolete := notes
		if len(notes) > 0 && notes[0].Content == string(body) {
			obsolete = notes[1:]
		} else {
			attrs := map[string]string{"type": "usage", "workspace": t.workspace, "model": k.Model, "date": k.Date, "memory_key": j.id(k)}
			if err = xray.Remember(ctx, j.caller, j.server, j.id(k), string(body), "35d", attrs); err != nil {
				return err
			}
		}
		for _, n := range obsolete {
			res, err := j.caller.CallTool(ctx, j.server, "forget", map[string]any{"qn": n.QN})
			if err != nil || res == nil || res.IsError {
				return fmt.Errorf("removing superseded usage note for %s failed", j.id(k))
			}
		}
		t.mu.Lock()
		if t.days[k] == value {
			delete(t.dirty, k)
		}
		t.mu.Unlock()
	}
	t.mu.Lock()
	for k := range t.days {
		if k.Date < today && !t.dirty[k] {
			delete(t.days, k)
			delete(j.loaded, k)
		}
	}
	t.mu.Unlock()
	return nil
}
func (j *journal) runSync(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	err := j.sync(ctx)
	j.tracker.mu.Lock()
	defer j.tracker.mu.Unlock()
	if err != nil {
		j.tracker.storage = "X-Ray unavailable; counters buffered in memory"
		j.log.Warn().Err(err).Msg("usage sync failed")
		return
	}
	j.tracker.storage = "X-Ray session memory"
}

// Start restores counters before serving traffic. The returned function waits for
// the periodic worker, then flushes once after callers have stopped.
func (t *Tracker) Start(ctx context.Context, caller xray.ToolCaller, server string, log zerolog.Logger) func() {
	if caller == nil {
		return func() {}
	}
	j := journal{t, caller, server, map[key]bool{}, log}
	j.runSync(ctx)
	worker, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-worker.Done():
				return
			case <-tick.C:
				j.runSync(worker)
			}
		}
	}()
	return func() { cancel(); <-done; j.runSync(context.Background()) }
}
