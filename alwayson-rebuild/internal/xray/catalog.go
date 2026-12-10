// Package xray looks up service catalog records through an existing MCP session.
package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ToolCaller interface {
	CallTool(context.Context, string, string, map[string]any) (*mcp.CallToolResult, error)
}

var ErrServiceNotFound = errors.New("no exact service match")

type Service struct {
	QN         string         `json:"qn"`
	Title      string         `json:"title"`
	Kind       string         `json:"kind"`
	Content    string         `json:"content,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	Upstream   []string       `json:"upstream,omitempty"`
	Downstream []string       `json:"downstream,omitempty"`
}

// LookupService reads the exact named service in catalog, then fetches its full record.
func LookupService(ctx context.Context, caller ToolCaller, server, catalog, name string) (Service, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(catalog) == "" || strings.TrimSpace(server) == "" {
		return Service{}, errors.New("X-Ray lookup requires a server name, catalog map and service name")
	}
	var search struct {
		Results []Service `json:"results"`
	}
	args := map[string]any{"query": name, "map": catalog, "kind": "service"}
	if err := readTool(ctx, caller, server, "search_graph", args, &search); err != nil {
		return Service{}, err
	}
	var qn string
	for _, hit := range search.Results {
		if hit.Title != name || hit.Kind != "service" || !strings.HasPrefix(hit.QN, catalog+"//") {
			continue
		}
		if qn != "" && qn != hit.QN {
			return Service{}, fmt.Errorf("multiple services named %q in X-Ray map %q", name, catalog)
		}
		qn = hit.QN
	}
	if qn == "" {
		return Service{}, fmt.Errorf("%w for %q in X-Ray map %q", ErrServiceNotFound, name, catalog)
	}
	return serviceNode(ctx, caller, server, qn, name)
}

func serviceNode(ctx context.Context, caller ToolCaller, server, qn, name string) (Service, error) {
	// X-Ray returns directed relations on the full node. Search hits may omit them.
	var raw map[string]any
	if err := readTool(ctx, caller, server, "get_graph_node", map[string]any{"qn": qn}, &raw); err != nil {
		return Service{}, err
	}
	var node Service
	node.QN, _ = raw["qn"].(string)
	node.Kind, _ = raw["kind"].(string)
	node.Title, _ = raw["title"].(string)
	node.Content, _ = raw["content"].(string)
	node.Attrs, _ = raw["attrs"].(map[string]any)
	node.Upstream = relationIDs(raw, "calls", "depends_on", "dependencies", "upstream")
	node.Downstream = relationIDs(raw, "called_by", "depended_by", "dependents", "downstream")
	if node.QN != qn || node.Kind != "service" || node.Title != name {
		return Service{}, fmt.Errorf("get_graph_node returned a different service than the search hit %q", qn)
	}
	return node, nil
}

// Prefer a qualified name when a relation includes both an ID and a display name.
func relationIDs(node map[string]any, keys ...string) []string {
	var ids []string
	edges, _ := node["edges"].(map[string]any)
	relations, _ := node["relations"].(map[string]any)
	attrs, _ := node["attrs"].(map[string]any)
	for _, fields := range []map[string]any{node, edges, relations, attrs} {
		for _, key := range keys {
			items, _ := fields[key].([]any)
			for _, item := range items {
				id, _ := item.(string)
				if ref, ok := item.(map[string]any); ok {
					if kind, _ := ref["kind"].(string); kind != "" && !strings.EqualFold(kind, "service") {
						continue
					}
					for _, field := range []string{"qn", "QN", "name", "title"} {
						if value, _ := ref[field].(string); value != "" {
							id = value
							break
						}
					}
				}
				if id = strings.TrimSpace(id); id != "" {
					ids = append(ids, id)
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func readTool(ctx context.Context, caller ToolCaller, server, tool string, args map[string]any, out any) error {
	result, err := caller.CallTool(ctx, server, tool, args)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("X-Ray server %q could not complete %s", server, tool)
	}
	if result == nil || result.IsError {
		return fmt.Errorf("X-Ray server %q reported a tool error for %s", server, tool)
	}
	var raw []byte
	if result.StructuredContent != nil {
		raw, err = json.Marshal(result.StructuredContent)
	} else if len(result.Content) == 1 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			raw = []byte(text.Text)
		}
	}
	if err != nil || len(raw) == 0 {
		return fmt.Errorf("%s returned no JSON payload", tool)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s: %w", tool, err)
	}
	return nil
}

var podSuffix = regexp.MustCompile(`-([0-9]+|[a-z0-9]{8,10}-[a-z0-9]{5})$`)

// ServiceNames gives the analyzer and the query tools the same catalog lookup order.
func ServiceNames(kind, name string) []string {
	if kind == "Pod" {
		if owner := podSuffix.ReplaceAllString(name, ""); owner != "" && owner != name {
			return []string{name, owner}
		}
	}
	return []string{name}
}

// ListServices selects the service kind in the configured map. Refuse a partial
// source set because filtering or paging it would give a misleading total.
func ListServices(ctx context.Context, caller ToolCaller, server, catalog string) ([]Service, error) {
	var page struct {
		Selected int
		Results  []Service
	}
	args := map[string]any{"query": "services", "kind": "service", "map": catalog, "limit": 1000}
	if err := readTool(ctx, caller, server, "search_graph", args, &page); err != nil {
		return nil, err
	}
	if page.Selected > len(page.Results) {
		return nil, fmt.Errorf("X-Ray returned only %d of %d services", len(page.Results), page.Selected)
	}
	var out []Service
	for _, hit := range page.Results {
		if hit.Kind == "service" && strings.HasPrefix(hit.QN, catalog+"//") {
			node, err := serviceNode(ctx, caller, server, hit.QN, hit.Title)
			if err != nil {
				return nil, err
			}
			out = append(out, node)
		}
	}
	return out, nil
}
