package reflection

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"google.golang.org/genai"
	eventsv1 "k8s.io/api/events/v1"
)

func TestChangesDrainAtDebounceOrGap(t *testing.T) {
	q := NewChanges()
	var store issue.Store
	store.OnChange = q.Notify
	key := issue.Key{Object: "checkout"}
	cfg := Config{IssueDebounce: 45 * time.Second, MinGap: 30 * time.Minute, CriticalBypass: true}
	i, _ := store.OpenOrAppend(key, issue.Observation{}, issue.Warning, xray.Service{Title: "lab-checkout"})
	at := q.last
	if _, due := q.take(at, at, time.Time{}, cfg); !due.Equal(at.Add(cfg.IssueDebounce)) {
		t.Fatal(due)
	}
	i, _ = store.OpenOrAppend(key, issue.Observation{}, issue.Warning, i.Service)
	store.SaveDecision(key, i)
	if q.last != at {
		t.Fatal("append or same decision postponed debounce")
	}
	if ids, _ := q.take(at.Add(cfg.IssueDebounce), at, time.Time{}, cfg); !slices.Equal(ids, []string{i.ID}) {
		t.Fatal(ids)
	}
	i.Severity = issue.Critical
	store.SaveDecision(key, i)
	if ids, _ := q.take(q.last.Add(cfg.IssueDebounce), at, time.Time{}, cfg); len(ids) != 1 {
		t.Fatal("escalation waited for gap")
	}
	i.Status = "closed"
	store.SaveDecision(key, i)
	if ids, due := q.take(at.Add(time.Minute), at, time.Time{}, cfg); len(ids) != 0 || !due.Equal(at.Add(cfg.MinGap)) {
		t.Fatal(ids, due)
	}
	if ids, _ := q.take(at.Add(cfg.MinGap), at, time.Time{}, cfg); len(ids) != 1 {
		t.Fatal("lost close")
	}
}

func TestFactsStayCurrentOnRepeat(t *testing.T) {
	var store issue.Store
	key := issue.Key{Object: "checkout"}
	i, _ := store.OpenOrAppend(key, issue.Observation{}, issue.Warning, xray.Service{Title: "lab-checkout"})
	before := IssueFacts(store.List())
	store.OpenOrAppend(key, issue.Observation{}, issue.Warning, i.Service)
	if before.Version() != IssueFacts(store.List()).Version() {
		t.Fatal("repeat made health stale")
	}
	i.Status = "closed"
	store.SaveDecision(key, i)
	after := IssueFacts(store.List())
	if after.Version() == before.Version() || len(after.Open) != 0 || after.LastChange.Before(before.LastChange) {
		t.Fatal(after)
	}
}

type healthSignal struct {
	noteServer
	written chan struct{}
}

func (s *healthSignal) CallTool(ctx context.Context, server, name string, args map[string]any) (*sdk.CallToolResult, error) {
	out, err := s.noteServer.CallTool(ctx, server, name, args)
	if name == "remember" && strings.Contains(args["attrs"].(string), "type=health") {
		s.written <- struct{}{}
	}
	return out, err
}

func TestIssueOpenStartsPassAndRepairsSummary(t *testing.T) {
	for _, corrects := range []bool{false, true} {
		t.Run(fmt.Sprint("corrects=", corrects), func(t *testing.T) {
			x := &healthSignal{written: make(chan struct{}, 1)}
			memory := Memory{Caller: x, Server: "xray", Workspace: "alwayson-lab"}
			if err := memory.apply(t.Context(), submission{Summary: "No open issues."}, "scheduled", "fixture", "prompt", "previous", IssueFacts(nil).Version()); err != nil {
				t.Fatal(err)
			}
			<-x.written
			p := Prompt{Memory: memory, TTL: time.Hour, loaded: time.Now(), node: xray.Service{QN: "session//prompt", Content: "Review."}}
			q := NewChanges()
			store := issue.Store{OnChange: q.Notify}
			turns := 0
			l := Loop{Changes: q, Prompt: &p, Issues: store.List, Events: func() ([]*eventsv1.Event, error) { return nil, nil }, Log: zerolog.Nop(),
				Config: Config{Model: "fixture", Check: time.Hour, Interval: time.Hour, MinGap: 30 * time.Minute, Stale: time.Hour, IssueDebounce: time.Millisecond, CriticalBypass: true, Timeout: time.Second, CallTimeout: time.Second},
				Query:  func(context.Context, string, map[string]any) (any, error) { return store.List(), nil },
				Generate: func(_ context.Context, _ string, h []*genai.Content, _ *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
					turns++
					name, args := "get_issues", map[string]any{}
					if !strings.Contains(h[0].Parts[0].Text, `"warning":1`) {
						t.Error("missing warning count in first turn")
					}
					if turns >= 2 {
						name = "submit_reflection"
						args["health_summary"] = "Healthy with no open issues."
						if turns == 3 {
							resp := h[len(h)-1].Parts[0].FunctionResponse
							if resp == nil || resp.Response["error"] == nil {
								t.Error("missing correction")
							}
							if corrects {
								args["health_summary"] = "One open warning issue affects lab-checkout."
							}
						}
					}
					content := &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: name, Args: args}}}}
					return &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{Content: content}}}, nil
				}}
			stop, err := l.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			store.OpenOrAppend(issue.Key{Object: "lab-checkout-42"}, issue.Observation{Count: 1}, issue.Warning, xray.Service{Title: "lab-checkout"})
			select {
			case <-x.written:
			case <-time.After(4 * time.Second):
				stop()
				t.Fatal("issue did not trigger reflection")
			}
			stop()
			rows, err := memory.Health(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			want := "1 open warning issue: lab-checkout (iss-1)."
			if corrects {
				want = "One open warning issue affects lab-checkout."
			}
			if turns != 3 || rows[0].Trigger != "issue_change" || rows[0].Summary != want || rows[0].IssueVersion != IssueFacts(store.List()).Version() {
				t.Fatal(turns, rows)
			}
		})
	}
}
