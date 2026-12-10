package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/reflection"
	"alwayson-rebuild/internal/ui"
	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type healthNote struct{ version string }

func (n healthNote) CallTool(_ context.Context, _, tool string, _ map[string]any) (*sdk.CallToolResult, error) {
	node := xray.Service{QN: "session//health", Kind: "Memory", Content: "No open issues.", Attrs: map[string]any{"workspace": "alwayson-lab", "type": "health", "memory_key": "health:alwayson-lab", "issue_version": n.version}}
	var payload any = node
	if tool == "search_graph" {
		payload = map[string]any{"results": []xray.Service{node}}
	}
	return &sdk.CallToolResult{StructuredContent: payload}, nil
}

func TestHealthBannerTracksTheSnapshotReviewed(t *testing.T) {
	var store issue.Store
	s := Sources{Workspace: "alwayson-lab", ListIssues: store.List, XRay: healthNote{reflection.IssueFacts(store.List()).Version()}}
	newServer("alwayson-reader", s) // Check the generated MCP tool schemas too.
	handler := ui.Options{Query: s.Review}.Handler()
	read := func() healthPage {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil))
		var p healthPage
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return p
	}
	if p := read(); !p.Current || p.Live == nil || len(p.Live.Open) != 0 {
		t.Fatal(p)
	}
	store.OpenOrAppend(issue.Key{Object: "lab-checkout-42"}, issue.Observation{Count: 1}, issue.Warning, xray.Service{Title: "lab-checkout"})
	if p := read(); p.Current || p.Live.Counts[issue.Warning] != 1 || p.Live.Open[0].ID != "iss-1" {
		t.Fatal(p)
	}
}
