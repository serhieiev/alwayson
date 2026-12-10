package xray

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Remember writes to X-Ray's session memory. The catalog map belongs only on search_graph.
func Remember(ctx context.Context, caller ToolCaller, server, title, text, ttl string, attrs map[string]string) error {
	fields := make([]string, 0, len(attrs))
	for key, value := range attrs {
		fields = append(fields, key+"="+value)
	}
	sort.Strings(fields)
	result, err := caller.CallTool(ctx, server, "remember", map[string]any{
		"title": title, "text": text, "ttl": ttl, "attrs": strings.Join(fields, ","),
	})
	if err != nil || result == nil || result.IsError {
		return fmt.Errorf("X-Ray remember failed on %q", server)
	}
	return nil
}

// Notes searches only Memory nodes in the session map. Read full nodes because
// a search preview may omit attributes or truncate the system instruction.
func Notes(ctx context.Context, caller ToolCaller, server, query, attr string, limit int) ([]Service, error) {
	const memoryMap = "session"
	var hits struct{ Results []Service }
	args := map[string]any{"map": memoryMap, "kind": "Memory", "query": query, "attr": attr, "limit": limit, "order": "at:desc"}
	if err := readTool(ctx, caller, server, "search_graph", args, &hits); err != nil {
		return nil, err
	}
	var notes []Service
	for _, hit := range hits.Results {
		if hit.Kind != "Memory" || !strings.HasPrefix(hit.QN, memoryMap+"//") {
			return nil, fmt.Errorf("unexpected X-Ray memory search result")
		}
		var node Service
		if err := readTool(ctx, caller, server, "get_graph_node", map[string]any{"qn": hit.QN}, &node); err != nil {
			return nil, err
		}
		if node.QN != hit.QN || node.Kind != "Memory" {
			return nil, fmt.Errorf("X-Ray returned a different memory node")
		}
		notes = append(notes, node)
	}
	return notes, nil
}
