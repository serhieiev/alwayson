package mcp

import (
	"context"
	"os"
	"runtime"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

func TestUpstreamFlags(t *testing.T) {
	specs, err := ParseUpstreams([]string{"local=http://127.0.0.1:8090", "stdio=cmd:program --read-only", "other=https://example.org/custom"},
		[]string{"local:X-Lab=one=two"})
	if err != nil {
		t.Fatal(err)
	}
	if specs[0].endpoint != "http://127.0.0.1:8090/mcp" || specs[0].headers.Get("X-Lab") != "one=two" ||
		specs[1].command[1] != "--read-only" || specs[2].endpoint != "https://example.org/custom" {
		t.Fatal("incorrect endpoint, command arguments or header")
	}
	for _, invalid := range [][]string{{"same=cmd:one", "same=cmd:two"}, {"empty=cmd:"}, {"bad=file:///mcp"}} {
		if _, err := ParseUpstreams(invalid, nil); err == nil {
			t.Errorf("accepted %v", invalid)
		}
	}
	if _, err := ParseUpstreams(nil, []string{"missing:X-Lab=value"}); err == nil {
		t.Error("accepted a header for a missing server")
	}
}

func TestStdioRoundTrip(t *testing.T) {
	// Run a real SDK stdio server in a child copy of this test binary.
	if os.Getenv("ALWAYSON_TEST_STDIO") == "1" {
		if err := newServer("test-reader", Sources{}).Run(context.Background(), &sdk.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	t.Setenv("ALWAYSON_TEST_STDIO", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	specs := []upstream{{name: "missing", command: []string{"/nonexistent/alwayson-mcp-test"}},
		{name: "child", command: []string{exe, "-test.run=^TestStdioRoundTrip$"}}}
	sessions := Connect(t.Context(), specs, zerolog.Nop())
	defer sessions.Close()
	if len(sessions) != 1 {
		t.Fatalf("got %d active sessions, want one", len(sessions))
	}
	res, err := sessions.CallTool(t.Context(), "child", "get_version", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	fields, ok := res.StructuredContent.(map[string]any)
	if !ok || res.IsError || fields["goVersion"] != runtime.Version() || fields["kubeContext"] != "test-reader" {
		t.Fatalf("unexpected get_version result: %+v", res)
	}
}
