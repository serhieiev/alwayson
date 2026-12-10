package mcp

import (
	"context"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type labFixture struct {
	server, tool string
	args         map[string]any
}

func (f *labFixture) CallTool(_ context.Context, server, tool string, args map[string]any) (*sdk.CallToolResult, error) {
	f.server, f.tool, f.args = server, tool, args
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.EmbeddedResource{Resource: &sdk.ResourceContents{Text: "readme fixture", URI: "test://readme"}}}}, nil
}

func TestReadOnlyLabGateway(t *testing.T) {
	f := &labFixture{}
	g := LabReads{caller: f, enabled: labReads}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"github_get_file_contents", map[string]any{"owner": "elsewhere", "repo": "alwayson", "path": "README.md"}},
		{"github_get_file_contents", map[string]any{"repo": "other/repo", "path": "README.md"}},
		{"github_get_file_contents", map[string]any{"repo": "alwayson", "path": "../README.md"}},
		{"k8s_pods_list_in_namespace", map[string]any{"namespace": "kube-system"}},
		{"k8s_resources_list", map[string]any{"kind": "Secret"}},
		{"k8s_resources_delete", nil},
		{"github_get_release_by_tag", map[string]any{"repo": "alwayson", "tag": "../../release"}},
	} {
		if _, err := g.call(t.Context(), tc.name, tc.args); err == nil || f.tool != "" {
			t.Fatalf("unexpected forwarding: %s", tc.name)
		}
	}
	out, err := g.call(t.Context(), "github_get_file_contents", map[string]any{"repo": "alwayson", "path": "README.md"})
	if err != nil || out.Text != "readme fixture" || f.args["owner"] != "triageagent-dev" {
		t.Fatal(out, f.args, err)
	}
	_, err = g.call(t.Context(), "k8s_resources_list", map[string]any{"kind": "Deployment"})
	if err != nil || f.args["namespace"] != "alwayson-lab" || f.args["apiVersion"] != "apps/v1" {
		t.Fatal(f.args, err)
	}
	_, err = g.call(t.Context(), "k8s_pods_list_in_namespace", nil)
	if err != nil || f.server != "k8s" || f.tool != "pods_list_in_namespace" || f.args["namespace"] != "alwayson-lab" {
		t.Fatal(f, err)
	}
	if len(g.Declarations()) != 4 {
		t.Fatal(g.Declarations())
	}
	if len((LabReads{}).Declarations()) != 0 {
		t.Fatal("advertised disconnected tools")
	}
}
