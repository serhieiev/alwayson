package mcp

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

type headerTransport http.Header

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for key, values := range h {
		req.Header[key] = values
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (s upstream) transport() sdk.Transport {
	if len(s.command) > 0 {
		return &sdk.CommandTransport{Command: exec.Command(s.command[0], s.command[1:]...)}
	}
	t := &sdk.StreamableClientTransport{Endpoint: s.endpoint}
	if len(s.headers) > 0 {
		// Keep caller-supplied headers on the configured endpoint.
		t.HTTPClient = &http.Client{Transport: headerTransport(s.headers),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return t
}

type Sessions map[string]*sdk.ClientSession

func Connect(ctx context.Context, specs []upstream, log zerolog.Logger) Sessions {
	sessions := make(Sessions)
	client := sdk.NewClient(&sdk.Implementation{Name: "alwayson-rebuild", Version: Version}, nil)
	for _, spec := range specs {
		if ctx.Err() != nil {
			break
		}
		connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		session, err := client.Connect(connectCtx, spec.transport(), nil)
		var names []string
		if err == nil {
			for tool, listErr := range session.Tools(connectCtx, nil) {
				if listErr != nil {
					err = listErr
					break
				}
				names = append(names, tool.Name)
			}
		}
		cancel()
		if err != nil {
			if session != nil {
				session.Close()
			}
			// Transport errors can contain URLs or command arguments with credentials.
			log.Warn().Str("server", spec.name).Msg("MCP upstream unavailable during connection or tool discovery")
			continue
		}
		sessions[spec.name] = session
		log.Info().Str("server", spec.name).Strs("tools", names).Msg("MCP upstream connected")
	}
	return sessions
}

func (sessions Sessions) CallTool(ctx context.Context, server, name string, args map[string]any) (*sdk.CallToolResult, error) {
	session := sessions[server]
	if session == nil {
		return nil, fmt.Errorf("MCP server %q is not connected", server)
	}
	return session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
}

func (sessions Sessions) Close() {
	for _, session := range sessions {
		session.Close()
	}
}

// UsageMemory owns a reconnectable session. It is called serially by the usage
// journal, including after a failed startup connection or an X-Ray restart.
type UsageMemory struct {
	spec     upstream
	log      zerolog.Logger
	sessions Sessions
}

func UsageUpstream(specs []upstream, name string, log zerolog.Logger) *UsageMemory {
	for _, spec := range specs {
		if spec.name == name {
			return &UsageMemory{spec: spec, log: log}
		}
	}
	return nil
}
func (m *UsageMemory) CallTool(ctx context.Context, server, name string, args map[string]any) (*sdk.CallToolResult, error) {
	if m.sessions == nil {
		m.sessions = Connect(ctx, []upstream{m.spec}, m.log)
	}
	res, err := m.sessions.CallTool(ctx, server, name, args)
	if err != nil {
		m.Close()
	}
	return res, err
}
func (m *UsageMemory) Close() { m.sessions.Close(); m.sessions = nil }
