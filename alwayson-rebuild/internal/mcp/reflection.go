package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"alwayson-rebuild/internal/reflection"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Reflection uses the same handlers as MCP clients. Its tool declarations expose
// only the service and reason filters needed for a bounded workspace review.
func (s Sources) Review(ctx context.Context, name string, args map[string]any) (any, error) {
	if IsLabRead(name) {
		return s.Lab.call(ctx, name, args)
	}
	service, _ := args["service"].(string)
	filters := Filters{Service: service, Limit: 12}
	switch name {
	case "get_issues":
		status, _ := args["status"].(string)
		id, _ := args["issue_id"].(string)
		_, p, err := s.getIssues(ctx, nil, issueArgs{Filters: filters, Status: status, IssueID: id})
		return p, err
	case "get_events":
		reason, _ := args["reason"].(string)
		_, p, err := s.getEvents(ctx, nil, eventArgs{Filters: filters, Reason: reason})
		return p, err
	case "get_services":
		_, p, err := s.getServices(ctx, nil, filters)
		return p, err
	case "get_dependencies":
		var input dependencyArgs
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, fmt.Errorf("invalid dependency arguments: %w", err)
		}
		_, result, err := s.getDependencies(ctx, nil, input)
		return result, err
	case "get_usage":
		return s.Usage.Snapshot(), nil
	case "get_health":
		_, p, err := s.getHealth(ctx, nil, healthArgs{})
		return p, err
	default:
		return nil, fmt.Errorf("unknown review tool %q", name)
	}
}

type healthPage struct {
	Items   []reflection.Health `json:"items"`
	Total   int                 `json:"total"`
	Live    *reflection.Facts   `json:"live,omitempty"`
	Current bool                `json:"current"`
}

type healthArgs struct {
	Workspace string `json:"workspace,omitempty"`
}

func (s Sources) getHealth(ctx context.Context, _ *sdk.CallToolRequest, args healthArgs) (*sdk.CallToolResult, healthPage, error) {
	if s.XRay == nil {
		return nil, healthPage{}, errors.New("get_health requires the X-Ray upstream")
	}
	rows := []reflection.Health{}
	if args.Workspace == "" || args.Workspace == s.Workspace {
		m := reflection.Memory{Caller: s.XRay, Server: s.Server, Workspace: s.Workspace}
		var err error
		rows, err = m.Health(ctx)
		if err != nil {
			return nil, healthPage{}, err
		}
	}
	page := healthPage{Items: rows, Total: len(rows)}
	if s.ListIssues != nil && (args.Workspace == "" || args.Workspace == s.Workspace) {
		facts := reflection.IssueFacts(s.ListIssues())
		page.Live = &facts
		page.Current = len(rows) > 0 && rows[0].IssueVersion == facts.Version()
	}
	return nil, page, nil
}
