package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const dependencyDescription = "Walk recorded service dependencies in X-Ray. Up follows what the service depends on. Down follows services depending on it. Defaults to both directions and one hop."

type dependencyArgs struct {
	Service   string `json:"service" jsonschema:"Exact service name or catalog-qualified name"`
	Direction string `json:"direction,omitempty" jsonschema:"up or down or both"`
	Depth     *int   `json:"depth,omitempty" jsonschema:"Maximum distance from 1 to 3"`
}

type hop struct {
	Service  string `json:"service"`
	QN       string `json:"qn,omitempty"`
	Distance int    `json:"distance"`
	Via      string `json:"via"`
}

type dependencies struct {
	Service    string `json:"service"`
	QN         string `json:"qn"`
	Direction  string `json:"direction"`
	Depth      int    `json:"depth"`
	Upstream   []hop  `json:"upstream"`
	Downstream []hop  `json:"downstream"`
}

// IDs are QNs for catalog services. Preserve a recorded external endpoint as a leaf.
type serviceGraph struct {
	byQN     map[string]xray.Service
	byName   map[string]string
	up, down map[string][]string
}

func indexServices(nodes []xray.Service) serviceGraph {
	g := serviceGraph{map[string]xray.Service{}, map[string]string{}, map[string][]string{}, map[string][]string{}}
	for _, node := range nodes {
		g.byQN[node.QN] = node
		qn, exists := g.byName[node.Title]
		if exists && qn != node.QN {
			g.byName[node.Title] = "" // An unqualified reference cannot select between these services.
		} else {
			g.byName[node.Title] = node.QN
		}
	}
	add := func(caller, dependency string) {
		if caller == dependency {
			return
		}
		g.up[caller] = append(g.up[caller], dependency)
		g.down[dependency] = append(g.down[dependency], caller)
	}
	for _, node := range nodes {
		for _, id := range node.Upstream {
			add(node.QN, g.canonical(id))
		}
		for _, id := range node.Downstream {
			add(g.canonical(id), node.QN)
		}
	}
	for _, edges := range []map[string][]string{g.up, g.down} {
		for id, neighbors := range edges {
			slices.Sort(neighbors)
			edges[id] = slices.Compact(neighbors)
		}
	}
	return g
}

func (g serviceGraph) canonical(id string) string {
	if qn := g.byName[id]; qn != "" {
		return qn
	}
	return id
}

func (g serviceGraph) name(id string) string {
	if svc, ok := g.byQN[id]; ok {
		return svc.Title
	}
	return id
}

// Walk breadth first so a shared dependency receives its shortest distance.
// Each direction gets its own visited set, seeded with the starting service.
func (g serviceGraph) walk(root string, edges map[string][]string, depth int) []hop {
	out := []hop{}
	seen := map[string]bool{root: true}
	level := []string{root}
	for distance := 1; distance <= depth && len(level) > 0; distance++ {
		var next []string
		for _, from := range level {
			for _, id := range edges[from] {
				if seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, hop{Service: g.name(id), QN: g.byQN[id].QN, Distance: distance, Via: g.name(from)})
				if _, known := g.byQN[id]; known {
					next = append(next, id)
				}
			}
		}
		level = next
	}
	return out
}

func (src Sources) getDependencies(ctx context.Context, _ *sdk.CallToolRequest, args dependencyArgs) (*sdk.CallToolResult, dependencies, error) {
	out := dependencies{Direction: args.Direction, Depth: 1, Upstream: []hop{}, Downstream: []hop{}}
	service := strings.TrimSpace(args.Service)
	if service == "" {
		return nil, out, fmt.Errorf("service is required")
	}
	if out.Direction == "" {
		out.Direction = "both"
	}
	if out.Direction != "up" && out.Direction != "down" && out.Direction != "both" {
		return nil, out, fmt.Errorf("direction must be up, down or both")
	}
	if args.Depth != nil {
		out.Depth = *args.Depth
	}
	if out.Depth < 1 || out.Depth > 3 {
		return nil, out, fmt.Errorf("depth must be from 1 to 3")
	}
	nodes, err := src.catalog(ctx)
	if err != nil {
		return nil, out, err
	}
	graph := indexServices(nodes)
	if qn, exists := graph.byName[service]; exists && qn == "" {
		return nil, out, fmt.Errorf("ambiguous service %q; supply its catalog-qualified name", service)
	}
	root, ok := graph.byQN[graph.canonical(service)]
	if !ok {
		var matches []string
		for _, node := range nodes {
			if strings.HasSuffix(node.Title, "-"+service) {
				matches = append(matches, node.QN)
			}
		}
		if len(matches) > 0 {
			slices.Sort(matches)
			return nil, out, fmt.Errorf("unknown catalog service %q; matching qualified names: %s", service, strings.Join(matches, ", "))
		}
		return nil, out, fmt.Errorf("unknown catalog service %q", service)
	}
	out.Service, out.QN = root.Title, root.QN
	if out.Direction != "down" {
		out.Upstream = graph.walk(root.QN, graph.up, out.Depth)
	}
	if out.Direction != "up" {
		out.Downstream = graph.walk(root.QN, graph.down, out.Depth)
	}
	return nil, out, nil
}
