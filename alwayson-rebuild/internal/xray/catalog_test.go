package xray

import (
	"context"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type toolFunc func(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error)

func (f toolFunc) CallTool(ctx context.Context, server, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	return f(ctx, server, tool, args)
}

func TestLookupScopesSearchAndReadsExactNode(t *testing.T) {
	const qn = "catalog//services.json::checkout"
	var calls []string
	caller := toolFunc(func(_ context.Context, server, tool string, args map[string]any) (*mcp.CallToolResult, error) {
		calls = append(calls, tool)
		if server != "memory" {
			t.Fatalf("unexpected upstream %q", server)
		}
		switch tool {
		case "search_graph":
			if !reflect.DeepEqual(args, map[string]any{"query": "checkout", "map": "catalog", "kind": "service"}) {
				t.Fatalf("unexpected search arguments: %v", args)
			}
			return &mcp.CallToolResult{StructuredContent: map[string]any{"results": []Service{
				{Title: "checkout", Kind: "service", QN: "other//services.json::checkout"},
				{Title: "checkout-api", Kind: "service", QN: "catalog//services.json::checkout-api"},
				{Title: "checkout", Kind: "service", QN: qn},
			}}}, nil
		case "get_graph_node":
			if !reflect.DeepEqual(args, map[string]any{"qn": qn}) {
				t.Fatalf("unexpected node arguments: %v", args)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"qn":"catalog//services.json::checkout","kind":"service","title":"checkout","attrs":{"team":"lab-platform"}}`}}}, nil
		default:
			t.Fatalf("unexpected tool %q", tool)
			return nil, nil
		}
	})
	node, err := LookupService(t.Context(), caller, "memory", "catalog", "checkout")
	if err != nil {
		t.Fatal(err)
	}
	if node.QN != qn || node.Attrs["team"] != "lab-platform" || !reflect.DeepEqual(calls, []string{"search_graph", "get_graph_node"}) {
		t.Fatalf("unexpected result %+v after calls %v", node, calls)
	}
}

func TestLookupStopsOnMissingOrAmbiguousHit(t *testing.T) {
	for _, hits := range [][]Service{nil, {
		{Title: "checkout", Kind: "service", QN: "catalog//one::checkout"},
		{Title: "checkout", Kind: "service", QN: "catalog//two::checkout"},
	}} {
		caller := toolFunc(func(_ context.Context, _, tool string, _ map[string]any) (*mcp.CallToolResult, error) {
			if tool != "search_graph" {
				t.Fatalf("unexpected tool %s", tool)
			}
			return &mcp.CallToolResult{StructuredContent: map[string]any{"results": hits}}, nil
		})
		if _, err := LookupService(t.Context(), caller, "xray", "catalog", "checkout"); err == nil {
			t.Fatal("expected lookup error")
		}
	}
}
