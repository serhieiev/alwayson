package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"google.golang.org/genai"
)

// The public tool inputs omit owner, namespace, and kubeconfig. Those belong
// to the lab profile, independently of the caller (MCP, chat or voice).
type labRead struct {
	server, tool, description string
	fields                    []string
}

var labReads = []labRead{
	{"k8s", "pods_list_in_namespace", "List Pods in the alwayson-lab kind namespace.", nil},
	{"k8s", "resources_list", "List a lab resource kind: Pod, Deployment, ReplicaSet, StatefulSet, DaemonSet, or Event.", []string{"kind"}},
	{"github", "get_file_contents", "Read a text file from a repository in triageagent-dev. Supply a repository name and relative file path.", []string{"repo", "path"}},
	{"github", "get_release_by_tag", "Read a release by tag from a repository in triageagent-dev.", []string{"repo", "tag"}},
}

func (r labRead) name() string { return r.server + "_" + r.tool }

func IsLabRead(name string) bool {
	return slices.ContainsFunc(labReads, func(r labRead) bool { return r.name() == name })
}

type LabReads struct {
	caller  xray.ToolCaller
	enabled []labRead
}

func DiscoverLabReads(ctx context.Context, s Sessions, kubeContext, namespace string, log zerolog.Logger) (LabReads, error) {
	g := LabReads{caller: s}
	for _, server := range []string{"k8s", "github"} {
		session := s[server]
		if session == nil {
			continue
		}
		if server == "k8s" && (kubeContext != "alwayson-reader" || namespace != "alwayson-lab") {
			return g, errors.New("the k8s lab profile requires context alwayson-reader and namespace alwayson-lab")
		}
		discover, cancel := context.WithTimeout(ctx, 10*time.Second)
		var names []string
		for tool, err := range session.Tools(discover, nil) {
			if err != nil {
				cancel()
				return g, fmt.Errorf("could not list %s lab tools", server)
			}
			for _, r := range labReads {
				if r.server == server && r.tool == tool.Name {
					g.enabled = append(g.enabled, r)
					names = append(names, r.name())
				}
			}
		}
		cancel()
		log.Info().Str("server", server).Strs("tools", names).Msg("read-only controller tools")
	}
	return g, nil
}

var repoName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var labKinds = map[string]string{"Pod": "v1", "Deployment": "apps/v1", "ReplicaSet": "apps/v1", "StatefulSet": "apps/v1", "DaemonSet": "apps/v1", "Event": "events.k8s.io/v1"}

func (r labRead) arguments(input map[string]any) (map[string]any, error) {
	args := make(map[string]any)
	for key := range input {
		if !slices.Contains(r.fields, key) {
			return nil, fmt.Errorf("unexpected argument %q for %s", key, r.name())
		}
	}
	for _, key := range r.fields {
		val, ok := input[key].(string)
		if !ok || strings.TrimSpace(val) == "" {
			return nil, fmt.Errorf("expected a nonempty string for %s", key)
		}
		args[key] = val
	}
	if r.server == "k8s" {
		args["namespace"] = "alwayson-lab"
		if r.tool == "resources_list" {
			version, ok := labKinds[args["kind"].(string)]
			if !ok {
				return nil, errors.New("unsupported lab resource kind")
			}
			args["apiVersion"] = version
		}
	} else {
		repo := args["repo"].(string)
		if !repoName.MatchString(repo) || repo == "." || repo == ".." {
			return nil, errors.New("expected a repository name in triageagent-dev")
		}
		args["owner"] = "triageagent-dev"
		for _, field := range []string{"path", "tag"} {
			if segment, ok := args[field].(string); ok && (!fs.ValidPath(segment) || segment == "." || strings.ContainsAny(segment, `\%?#`)) {
				return nil, fmt.Errorf("expected a repository-relative %s", field)
			}
		}
	}
	return args, nil
}

type labResult struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (g LabReads) call(ctx context.Context, name string, input map[string]any) (labResult, error) {
	for _, r := range g.enabled {
		if r.name() != name {
			continue
		}
		args, err := r.arguments(input)
		if err != nil {
			return labResult{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res, err := g.caller.CallTool(ctx, r.server, r.tool, args)
		if err != nil || res == nil {
			return labResult{}, fmt.Errorf("%s transport failed", name)
		}
		if res.IsError {
			return labResult{}, fmt.Errorf("%s failed upstream; check the lab reader credential or repository access and requested resource", name)
		}
		var parts []string
		for _, c := range res.Content {
			switch v := c.(type) {
			case *sdk.TextContent:
				parts = append(parts, v.Text)
			case *sdk.EmbeddedResource:
				if v.Resource != nil {
					parts = append(parts, v.Resource.Text)
				}
			}
		}
		if len(parts) == 0 && res.StructuredContent != nil {
			data, err := json.Marshal(res.StructuredContent)
			if err != nil {
				return labResult{}, err
			}
			parts = append(parts, string(data))
		}
		text := []rune(strings.Join(parts, "\n"))
		return labResult{Text: string(text[:min(len(text), 24000)]), Truncated: len(text) > 24000}, nil
	}
	return labResult{}, fmt.Errorf("read-only tool %s is unavailable", name)
}

func (g LabReads) Declarations() []*genai.FunctionDeclaration {
	var decls []*genai.FunctionDeclaration
	for _, r := range g.enabled {
		d := &genai.FunctionDeclaration{Name: r.name(), Description: r.description}
		if len(r.fields) > 0 {
			d.Parameters = &genai.Schema{Type: genai.TypeObject, Properties: map[string]*genai.Schema{}, Required: r.fields}
			for _, key := range r.fields {
				d.Parameters.Properties[key] = &genai.Schema{Type: genai.TypeString}
			}
		}
		decls = append(decls, d)
	}
	return decls
}

func (g LabReads) register(s *sdk.Server) {
	for _, r := range g.enabled {
		props := map[string]any{}
		for _, key := range r.fields {
			props[key] = map[string]any{"type": "string"}
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(r.fields) > 0 {
			schema["required"] = r.fields
		}
		s.AddTool(&sdk.Tool{Name: r.name(), Description: r.description, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var args map[string]any
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return nil, err
				}
			}
			out, err := g.call(ctx, r.name(), args)
			if err != nil {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: err.Error()}}}, nil
			}
			return &sdk.CallToolResult{StructuredContent: out, Content: []sdk.Content{&sdk.TextContent{Text: out.Text}}}, nil
		})
	}
}
