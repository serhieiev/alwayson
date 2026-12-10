package mcp

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

type upstream struct {
	name     string
	endpoint string
	command  []string
	headers  http.Header
}

func ParseUpstreams(servers, headers []string) ([]upstream, error) {
	var specs []upstream
	names := make(map[string]int)
	for _, raw := range servers {
		name, target, ok := strings.Cut(raw, "=")
		name, target = strings.TrimSpace(name), strings.TrimSpace(target)
		if !ok || !httpguts.ValidHeaderFieldName(name) || target == "" {
			return nil, errors.New("--mcp-server expects name=url or name=cmd:program args")
		}
		if _, exists := names[name]; exists {
			return nil, fmt.Errorf("duplicate MCP server %q", name)
		}
		spec := upstream{name: name, headers: make(http.Header)}
		if command, ok := strings.CutPrefix(target, "cmd:"); ok {
			spec.command = strings.Fields(command)
			if len(spec.command) == 0 {
				return nil, fmt.Errorf("missing stdio command for %q", name)
			}
		} else {
			u, err := url.Parse(target)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return nil, fmt.Errorf("invalid HTTP endpoint for %q", name)
			}
			if u.Path == "" || u.Path == "/" {
				u.Path = "/mcp"
			}
			spec.endpoint = u.String()
		}
		names[name] = len(specs)
		specs = append(specs, spec)
	}
	for _, raw := range headers {
		name, field, named := strings.Cut(raw, ":")
		key, value, assigned := strings.Cut(field, "=")
		i, exists := names[name]
		if !named || !assigned || !exists || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) {
			return nil, errors.New("--mcp-header expects configured-server:Key=Value")
		}
		if specs[i].endpoint == "" {
			return nil, fmt.Errorf("HTTP header specified for stdio server %q", name)
		}
		specs[i].headers.Add(key, value)
	}
	return specs, nil
}
