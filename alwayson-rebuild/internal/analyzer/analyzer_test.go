package analyzer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/xray"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
)

type testCatalog struct {
	blast string
	notes []string
}

func (c *testCatalog) CallTool(_ context.Context, _, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	node := xray.Service{QN: "lab-services//catalog::lab-checkout", Title: "lab-checkout", Kind: "service",
		Attrs: map[string]any{"namespace": "alwayson-lab", "blast_radius": c.blast}}
	switch tool {
	case "search_graph":
		var hits []xray.Service
		if args["query"] == node.Title {
			hits = []xray.Service{node}
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"results": hits}}, nil
	case "get_graph_node":
		return &mcp.CallToolResult{StructuredContent: node}, nil
	case "remember":
		c.notes = append(c.notes, args["attrs"].(string))
		return &mcp.CallToolResult{}, nil
	default:
		return nil, errors.New("unexpected tool")
	}
}

func schedulingEvent() *eventsv1.Event {
	e := &eventsv1.Event{Type: "Warning", Reason: "FailedScheduling", Note: "no matching node"}
	e.UID, e.Name, e.ResourceVersion = "event-uid", "event-name", "10"
	e.Regarding.Kind, e.Regarding.Namespace, e.Regarding.Name = "Pod", "alwayson-lab", "lab-checkout-42"
	return e
}

func TestIngestAndDecideOnce(t *testing.T) {
	for _, tt := range []struct {
		name, blast, choice string
		modelErr            error
		start, final        issue.Severity
	}{
		{"remember only", "0.19", "", nil, "", ""},
		{"unknown blast", "", "", nil, "", ""},
		{"warning boundary", "0.2", "critical", nil, issue.Warning, issue.Critical},
		{"critical boundary clamps", "0.5", "info", nil, issue.Critical, issue.Warning},
		{"timeout retains start", "0.35", "", context.DeadlineExceeded, issue.Warning, issue.Warning},
		{"API error retains start", "0.35", "", errors.New("unavailable"), issue.Warning, issue.Warning},
	} {
		t.Run(tt.name, func(t *testing.T) {
			catalog := &testCatalog{blast: tt.blast}
			calls := 0
			a, err := New(Options{Server: "xray", Map: "lab-services", Warning: 0.2, Critical: 0.5, DecisionTimeout: time.Second}, catalog,
				func(_ context.Context, prompt string) (gemini.Decision, error) {
					calls++
					if prompt != "Service lab-checkout. Pod alwayson-lab/lab-checkout-42. FailedScheduling (count 1): no matching node" {
						t.Fatalf("unexpected decision input %q", prompt)
					}
					return gemini.Decision{Choice: tt.choice, Probability: 0.9}, tt.modelErr
				}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			ev := schedulingEvent()
			a.ingest(t.Context(), ev)
			update := ev.DeepCopy()
			update.ResourceVersion = "11"
			update.Series = &eventsv1.EventSeries{Count: 4}
			a.ingest(t.Context(), update)
			if tt.start == "" {
				if len(a.Issues.List()) != 0 || calls != 0 || len(catalog.notes) != 2 {
					t.Fatal("expected only Event notes")
				}
				return
			}
			if len(a.Issues.List()) != 1 || calls != 1 || len(catalog.notes) != 3 || !strings.Contains(catalog.notes[1], "type=issue") {
				t.Fatalf("issues=%d decisions=%d notes=%v", len(a.Issues.List()), calls, catalog.notes)
			}
			for _, i := range a.Issues.List() {
				if i.Starting != tt.start || i.Severity != tt.final || (i.Fallback != "") != (tt.modelErr != nil) ||
					i.PendingReflection != (tt.final != issue.Critical) || len(i.Events) != 2 || i.Events[1].Count != 4 {
					t.Fatalf("unexpected issue %+v", i)
				}
			}
		})
	}
}

func TestNoCatalogMatchHasNoSideEffects(t *testing.T) {
	catalog := &testCatalog{blast: "0.35"}
	a, err := New(Options{Map: "lab-services", Server: "xray", Warning: 0.2, Critical: 0.5, DecisionTimeout: time.Second}, catalog, nil, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	e := schedulingEvent()
	e.Regarding.Namespace = "other"
	a.ingest(t.Context(), e)
	e.Regarding.Name = "unknown-42"
	a.ingest(t.Context(), e)
	if len(a.Issues.List()) > 0 || len(catalog.notes) > 0 {
		t.Fatal("unmatched warning had side effects")
	}
}
