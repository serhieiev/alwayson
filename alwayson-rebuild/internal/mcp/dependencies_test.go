package mcp

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type dependencyCatalog map[string]map[string]any

func TestDependencyShortNameSuggestsCatalogMatches(t *testing.T) {
	catalog := dependencyCatalog{}
	for _, name := range []string{"lab-checkout", "demo-checkout"} {
		qn := "lab//catalog::" + name
		catalog[qn] = map[string]any{"title": name, "qn": qn, "kind": "service"}
	}
	src := Sources{XRay: catalog, Map: "lab", Server: "xray"}
	_, err := src.Review(t.Context(), "get_dependencies", map[string]any{"service": "checkout"})
	if err == nil || !strings.Contains(err.Error(), "lab//catalog::demo-checkout, lab//catalog::lab-checkout") {
		t.Fatalf("short name should report the candidate services: %v", err)
	}
}

func (c dependencyCatalog) CallTool(_ context.Context, _, tool string, args map[string]any) (*sdk.CallToolResult, error) {
	switch tool {
	case "search_graph":
		var hits []map[string]any
		for _, node := range c {
			hits = append(hits, map[string]any{"kind": "service", "qn": node["qn"], "title": node["title"]})
		}
		return &sdk.CallToolResult{StructuredContent: map[string]any{"results": hits}}, nil
	case "get_graph_node":
		if node, ok := c[args["qn"].(string)]; ok {
			return &sdk.CallToolResult{StructuredContent: node}, nil
		}
	}
	return nil, fmt.Errorf("unexpected tool call %s", tool)
}

func TestDependenciesThroughModelDispatcher(t *testing.T) {
	const prefix = "lab//catalog::"
	catalog := dependencyCatalog{}
	for _, name := range []string{"checkout", "cart", "db", "disk", "web"} {
		catalog[prefix+name] = map[string]any{"title": name, "qn": prefix + name, "kind": "service"}
	}
	// The catalog mixes names and QNs and records one edge on both endpoints.
	catalog[prefix+"checkout"]["calls"] = []any{"cart", map[string]string{"qn": prefix + "cart"}}
	catalog[prefix+"cart"]["called_by"] = []string{"checkout"}
	catalog[prefix+"cart"]["edges"] = map[string]any{"depends_on": []string{"db"}}
	catalog[prefix+"db"]["calls"] = []string{"disk", "checkout"}
	catalog[prefix+"web"]["calls"] = []string{"checkout"}
	src := Sources{XRay: catalog, Map: "lab", Server: "xray"}

	for _, tc := range []struct {
		dir      string
		depth    int
		up, down []string
	}{
		{"up", 1, []string{"cart:1:checkout"}, nil},
		{"up", 3, []string{"cart:1:checkout", "db:2:cart", "disk:3:db"}, nil},
		{"down", 2, nil, []string{"db:1:checkout", "web:1:checkout", "cart:2:db"}},
		{"both", 1, []string{"cart:1:checkout"}, []string{"db:1:checkout", "web:1:checkout"}},
	} {
		result, err := src.Review(t.Context(), "get_dependencies", map[string]any{"service": prefix + "checkout", "direction": tc.dir, "depth": float64(tc.depth)})
		if err != nil {
			t.Fatal(err)
		}
		out := result.(dependencies)
		summary := func(hops []hop) []string {
			var names []string
			for _, h := range hops {
				names = append(names, fmt.Sprintf("%s:%d:%s", h.Service, h.Distance, h.Via))
			}
			return names
		}
		if !reflect.DeepEqual(summary(out.Upstream), tc.up) || !reflect.DeepEqual(summary(out.Downstream), tc.down) {
			t.Fatalf("%s/%d: %+v", tc.dir, tc.depth, out)
		}
	}
	_, p, err := src.getServices(t.Context(), nil, Filters{Service: "checkout", Fields: []string{"upstream", "downstream", "dependents"}})
	if err != nil || p.Total != 1 || !reflect.DeepEqual(p.Items[0], row{"upstream": []string{prefix + "cart"}, "downstream": []string{prefix + "db", prefix + "web"}, "dependents": 2}) {
		t.Fatalf("direct edges: %+v %v", p, err)
	}

	for _, args := range []map[string]any{{}, {"service": "unknown"}, {"service": "cart", "depth": 0}, {"service": "cart", "depth": 4}, {"service": "cart", "depth": 1.5}, {"service": "cart", "direction": "wrong"}} {
		if _, err := src.Review(t.Context(), "get_dependencies", args); err == nil {
			t.Errorf("accepted %+v", args)
		}
	}
}
