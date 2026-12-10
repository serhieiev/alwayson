package reflection

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"google.golang.org/genai"
)

// The fake implements the same memory search, full-node read, and remember calls as X-Ray.
type noteServer struct{ nodes []xray.Service }

func (s *noteServer) CallTool(_ context.Context, _, tool string, args map[string]any) (*sdk.CallToolResult, error) {
	var result any
	switch tool {
	case "search_graph":
		k, v, _ := strings.Cut(args["attr"].(string), "=")
		hits := []xray.Service{}
		for i := len(s.nodes) - 1; i >= 0; i-- {
			if s.nodes[i].Attrs[k] == v {
				hits = append(hits, s.nodes[i])
			}
		}
		result = map[string]any{"results": hits[:min(len(hits), args["limit"].(int))]}
	case "get_graph_node":
		for _, n := range s.nodes {
			if n.QN == args["qn"] {
				result = n
				break
			}
		}
	case "remember":
		attrs := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano)}
		for _, pair := range strings.Split(args["attrs"].(string), ",") {
			k, v, _ := strings.Cut(pair, "=")
			attrs[k] = v
		}
		s.nodes = append(s.nodes, xray.Service{QN: fmt.Sprintf("session//note%d", len(s.nodes)), Kind: "Memory", Content: args["text"].(string), Attrs: attrs})
	default:
		return nil, fmt.Errorf("unexpected tool %q", tool)
	}
	return &sdk.CallToolResult{StructuredContent: result}, nil
}

func TestPromptAndHealthRoundTrip(t *testing.T) {
	ctx := t.Context()
	notes := &noteServer{}
	p := Prompt{Memory: Memory{Caller: notes, Server: "xray", Workspace: "alwayson-lab"}, Key: "reflection-system-prompt"}
	if _, err := p.Load(ctx); err == nil {
		t.Fatal("missing prompt accepted")
	}
	p.Seed = filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(p.Seed, []byte("Review the lab."), 0600); err != nil {
		t.Fatal(err)
	}
	n, err := p.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.Seed = filepath.Join(t.TempDir(), "unavailable")
	reused, err := p.Load(ctx)
	if err != nil || n.QN != reused.QN || len(notes.nodes) != 1 {
		t.Fatalf("prompt was not reused: %v", err)
	}

	const summary = "The lab-checkout proof Pod cannot be scheduled."
	turns := 0
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-3.8-flash:generateContent" {
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		var body struct {
			SystemInstruction genai.Content
			Contents          []*genai.Content
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.SystemInstruction.Parts) != 1 || body.SystemInstruction.Parts[0].Text != n.Content {
			t.Error("wrong prompt")
		}
		name, args := "get_issues", map[string]any{"service": "lab-checkout"}
		if turns > 0 {
			parts := body.Contents[len(body.Contents)-1].Parts
			if len(parts) != 1 || parts[0].FunctionResponse == nil || parts[0].FunctionResponse.ID != "call-1" {
				t.Error("missing tool response")
			}
			name, args = "submit_reflection", map[string]any{"health_summary": summary}
		}
		turns++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": name, "id": "call-1", "args": args}}}}}}})
	}))
	defer endpoint.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", endpoint.URL)
	t.Setenv("GEMINI_API_KEY", "local-test")
	t.Setenv("GOOGLE_API_KEY", "")
	model, err := gemini.New(ctx, gemini.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	loop := Loop{Config: Config{Model: "gemini-3.8-flash", CallTimeout: time.Second * 5, Timeout: time.Second * 15}, Prompt: &p, Generate: model.GenerateContent, Log: zerolog.Nop(),
		Query: func(_ context.Context, tool string, args map[string]any) (any, error) {
			if tool != "get_issues" || args["service"] != "lab-checkout" {
				t.Fatal("unexpected evidence query")
			}
			return map[string]any{"items": []any{map[string]any{"object": "lab-checkout-42", "reason": "FailedScheduling"}}}, nil
		}}
	if err := loop.RunPass(ctx, "change", Snapshot{Issues: []string{"lab-checkout"}}); err != nil {
		t.Fatal(err)
	}
	records, err := p.Memory.Health(ctx)
	if err != nil || turns != 2 || len(records) != 1 || records[0].Summary != summary || records[0].PromptQN != n.QN {
		t.Fatalf("health %+v, turns %d, err %v", records, turns, err)
	}
}

func TestSchedulingAndLimits(t *testing.T) {
	now := time.Now()
	c := Config{Interval: 3 * time.Hour, MinGap: 30 * time.Minute, Stale: 6 * time.Hour}
	snap := Snapshot{Pressure: []string{"FailedScheduling"}}
	state := schedule{attempt: now.Add(-time.Hour), success: now.Add(-time.Hour), fingerprint: "old"}
	if state.trigger(now, c, snap, "new") != "change" || state.trigger(now, c, snap, "old") != "" {
		t.Fatal("change detection")
	}
	state.attempt = now
	if state.trigger(now, c, snap, "new") != "" {
		t.Fatal("early-pass throttle")
	}
	if state.trigger(now.Add(3*time.Hour), c, snap, "old") != "scheduled" {
		t.Fatal("scheduled pressure review")
	}
	if state.trigger(now.Add(3*time.Hour), c, Snapshot{}, "old") != "" || state.trigger(now.Add(7*time.Hour), c, Snapshot{}, "old") != "scheduled" {
		t.Fatal("idle/stale check")
	}
	for _, args := range []map[string]any{{}, {"health_summary": "One. Two. Three."}, {"health_summary": "OK", "memory": []string{"a", "b", "c", "d"}}, {"health_summary": "OK", "messages": []string{"a", "b", "c", "d"}}} {
		if _, err := parseSubmission(args); err == nil {
			t.Errorf("accepted invalid submission %v", args)
		}
	}
}
