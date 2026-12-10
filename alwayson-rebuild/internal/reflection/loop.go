package reflection

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"

	"alwayson-rebuild/internal/issue"
	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
)

type Config struct {
	Model                                                string
	IssueDebounce                                        time.Duration
	CriticalBypass                                       bool
	Check, Interval, MinGap, Stale, CallTimeout, Timeout time.Duration
}

type Loop struct {
	Changes  *Changes
	Config   Config
	Prompt   *Prompt
	Generate Generate
	Query    Query
	Issues   func() []issue.Record
	Events   func() ([]*eventsv1.Event, error)
	Log      zerolog.Logger
}

type Snapshot struct {
	Issues   []string `json:"open_issues"`
	Facts    Facts    `json:"facts"`
	Pressure []string `json:"pressure_reasons"`
}

func (l *Loop) snapshot() (Snapshot, error) {
	var s Snapshot
	events, err := l.Events()
	if err != nil {
		return s, err
	}
	records := l.Issues()
	s.Facts = IssueFacts(records)
	for _, i := range records {
		if i.Status != "open" {
			continue
		}
		count := len(i.Events)
		if count > 0 {
			count = max(count, int(i.Events[count-1].Count))
		}
		s.Issues = append(s.Issues, fmt.Sprintf("%s service=%s object=%s severity=%s reason=%s count_bucket=%d", i.ID, i.Service.Title, i.Object, i.Severity, i.Reason, bits.Len(uint(count))))
	}
	seen := map[string]bool{}
	for _, e := range events {
		if e.Type != "Warning" || seen[e.Reason] {
			continue
		}
		switch e.Reason {
		case "FailedScheduling", "Evicted", "OOMKilled", "OOMKilling", "NodeNotReady", "NodeHasDiskPressure", "NodeHasMemoryPressure", "NodeHasPIDPressure":
			seen[e.Reason] = true
			s.Pressure = append(s.Pressure, e.Reason)
		}
	}
	slices.Sort(s.Issues)
	slices.Sort(s.Pressure)
	return s, nil
}

func (s Snapshot) fingerprint() string {
	data, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

type schedule struct {
	attempt, success time.Time
	fingerprint      string
}

func (s schedule) trigger(now time.Time, c Config, snap Snapshot, fp string) string {
	elapsed := now.Sub(s.attempt)
	due := s.attempt.IsZero() || elapsed >= c.Interval
	if due && (len(snap.Issues) > 0 || len(snap.Pressure) > 0 || s.success.IsZero() || now.Sub(s.success) >= c.Stale) {
		return "scheduled"
	}
	if elapsed >= c.MinGap && fp != s.fingerprint {
		return "change"
	}
	return ""
}

func (l *Loop) RunPass(ctx context.Context, trigger string, snap Snapshot) error {
	ctx, cancel := context.WithTimeout(ctx, l.Config.Timeout)
	defer cancel()
	n, err := l.Prompt.Load(ctx)
	if err != nil {
		return err
	}
	state, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	input := fmt.Sprintf("Review workspace %s. Trigger %s. Current state: %s. Use facts.counts and facts.open as the authoritative open issue counts, severities, IDs and services for this review. State the affected service and count by severity. Inspect live evidence and finish with submit_reflection.", l.Prompt.Memory.Workspace, trigger, state)
	out, err := l.converse(ctx, n.Content, input, snap.Facts)
	if err != nil {
		return err
	}
	if err = l.Prompt.Memory.apply(ctx, out, trigger, l.Config.Model, n.QN, snap.fingerprint(), snap.Facts.Version()); err != nil {
		return err
	}
	l.Log.Info().Str("trigger", trigger).Str("summary", out.Summary).Strs("message_drafts", out.Messages).Msg("reflection pass done")
	return nil
}

// Start runs one pass at a time and joins it before callers close upstream sessions.
func (l *Loop) Start(parent context.Context) (func(), error) {
	c := l.Config
	if strings.TrimSpace(c.Model) == "" || c.IssueDebounce < 0 || c.Check <= 0 || c.Interval <= 0 || c.MinGap <= 0 || c.Stale <= 0 || c.CallTimeout <= 0 || c.Timeout <= 0 || l.Generate == nil || l.Issues == nil {
		return nil, errors.New("reflection requires positive timing options, Gemini, and the analyzer")
	}
	if l.Changes == nil {
		l.Changes = NewChanges()
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		nextPoll := time.Now().Add(min(time.Minute, c.Check))
		timer := time.NewTimer(time.Until(nextPoll))
		var retryAfter time.Time
		defer timer.Stop()
		var s schedule
		loadCtx, stop := context.WithTimeout(ctx, 10*time.Second)
		prior, err := l.Prompt.Memory.Health(loadCtx)
		stop()
		if err != nil && ctx.Err() == nil {
			l.Log.Warn().Err(err).Msg("could not load prior reflection health")
		}
		if len(prior) > 0 {
			if at, err := time.Parse(time.RFC3339Nano, prior[0].At); err == nil {
				s = schedule{attempt: at, success: at, fingerprint: prior[0].Fingerprint}
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-l.Changes.wake:
			case <-timer.C:
			}
			now := time.Now()
			ids, due := l.Changes.take(now, s.attempt, retryAfter, c)
			poll := !now.Before(nextPoll)
			if poll {
				nextPoll = now.Add(c.Check)
			}
			if len(ids) > 0 || (poll && due.IsZero()) {
				snap, err := l.snapshot()
				if err == nil {
					fp := snap.fingerprint()
					trigger := "issue_change"
					if len(ids) == 0 {
						trigger = s.trigger(now, c, snap, fp)
					}
					if trigger != "" {
						l.Log.Info().Str("trigger", trigger).Strs("issue_ids", ids).Int("open_issues", len(snap.Issues)).Msg("reflection pass started")
						err = l.RunPass(ctx, trigger, snap)
						s.attempt = time.Now()
						if err == nil {
							s.success = s.attempt
							s.fingerprint = fp
						}
					}
				}
				if err != nil && ctx.Err() == nil {
					l.Log.Warn().Err(err).Msg("reflection check failed")
					if len(ids) > 0 {
						retryAfter = time.Now().Add(c.Check)
						for _, id := range ids {
							l.Changes.Notify(id, false)
						}
					}
				} else if len(ids) > 0 {
					retryAfter = time.Time{}
				}
			}
			next := nextPoll
			if !due.IsZero() && due.Before(next) {
				next = due
			}
			timer.Reset(time.Until(next))
		}
	}()
	return func() { cancel(); <-done }, nil
}
