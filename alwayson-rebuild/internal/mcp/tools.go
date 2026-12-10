package mcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"alwayson-rebuild/internal/controller"
	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/usage"
	"alwayson-rebuild/internal/xray"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	eventsv1 "k8s.io/api/events/v1"
)

// Sources belong to the running controller. The MCP handlers only read them.
type Sources struct {
	Lab                    LabReads
	Usage                  *usage.Tracker
	ListIssues             func() []issue.Record
	ListEvents             func() ([]*eventsv1.Event, error)
	XRay                   xray.ToolCaller
	Server, Map, Workspace string
}

type issueArgs struct {
	Filters
	Status  string `json:"status,omitempty" jsonschema:"open (default), closed, or any"`
	IssueID string `json:"issue_id,omitempty"`
}
type eventArgs struct {
	Filters
	UID    string `json:"uid,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func registerQueryTools(s *sdk.Server, src Sources) {
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true}
	sdk.AddTool(s, &sdk.Tool{Name: "get_dependencies", Description: dependencyDescription, Annotations: readOnly}, src.getDependencies)
	sdk.AddTool(s, &sdk.Tool{Name: "get_usage", Description: "Read this controller's per-model usage, local caps and reset times.", Annotations: readOnly}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, usage.Snapshot, error) {
		return nil, src.Usage.Snapshot(), nil
	})
	sdk.AddTool(s, &sdk.Tool{Name: "get_health", Description: "Read the latest successful reflection for the selected workspace from X-Ray.", Annotations: readOnly}, src.getHealth)
	sdk.AddTool(s, &sdk.Tool{Name: "get_issues", Description: "Query issues from the current analyzer process. event_uid identifies the latest observation.", Annotations: readOnly}, src.getIssues)
	sdk.AddTool(s, &sdk.Tool{Name: "get_events", Description: "Query current namespace Events in the informer cache. Severity is warning for Warning and info for Normal.", Annotations: readOnly}, src.getEvents)
	sdk.AddTool(s, &sdk.Tool{Name: "get_services", Description: "Query the X-Ray service catalog with direct upstream and downstream service IDs and a dependent count. last_seen is lookup time. Severity is the highest open issue severity when available.", Annotations: readOnly}, src.getServices)
}

func addService(r row, svc xray.Service) {
	r["service"] = svc.Title
	for _, key := range []string{"team", "domain"} {
		if v, ok := svc.Attrs[key].(string); ok {
			r[key] = v
		}
	}
	if tier, err := strconv.Atoi(fmt.Sprint(svc.Attrs["tier"])); err == nil {
		r["tier"] = tier
	}
	if blast, err := strconv.ParseFloat(fmt.Sprint(svc.Attrs["blast_radius"]), 64); err == nil && blast >= 0 && blast <= 1 {
		r["blast_radius"] = blast
	}
}

func (src Sources) getIssues(_ context.Context, _ *sdk.CallToolRequest, args issueArgs) (*sdk.CallToolResult, page, error) {
	if src.ListIssues == nil {
		return nil, page{}, errors.New("issue analysis requires --analyze")
	}
	status := args.Status
	if status == "" {
		status = "open"
	}
	if status != "open" && status != "closed" && status != "any" {
		return nil, page{}, errors.New("status must be open, closed, or any")
	}
	var rows []row
	for _, i := range src.ListIssues() {
		if status != "any" && status != i.Status || args.IssueID != "" && args.IssueID != i.ID {
			continue
		}
		last := i.Events[len(i.Events)-1]
		r := row{
			"issue_id": i.ID, "status": i.Status, "severity": string(i.Severity),
			"last_seen": i.LastSeen, "starting_severity": string(i.Starting),
			"verdict": i.Verdict, "fallback": i.Fallback, "object": i.Object, "reason": i.Reason,
			"event_uid": last.UID, "event_name": last.Name, "count": int(last.Count),
			"observations": len(i.Events),
		}
		addService(r, i.Service)
		rows = append(rows, r)
	}
	out, err := issues.selectPage(rows, args.Filters)
	return nil, out, err
}

func (src Sources) catalog(ctx context.Context) ([]xray.Service, error) {
	if src.XRay == nil {
		return nil, errors.New("catalog queries require the configured X-Ray upstream")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return xray.ListServices(ctx, src.XRay, src.Server, src.Map)
}

// GraphServices returns the supported catalog in one response for browser-side filtering.
func (src Sources) GraphServices(ctx context.Context, service string) (any, error) {
	_, result, err := src.getServices(ctx, nil, Filters{Service: service, Limit: 1000, Sort: "service:asc"})
	return result, err
}

func (src Sources) getServices(ctx context.Context, _ *sdk.CallToolRequest, f Filters) (*sdk.CallToolResult, page, error) {
	catalog, err := src.catalog(ctx)
	if err != nil {
		return nil, page{}, err
	}
	graph := indexServices(catalog)
	if qn, found := graph.byName[f.Service]; found && qn == "" {
		return nil, page{}, fmt.Errorf("ambiguous service %q", f.Service)
	}
	highest := map[string]issue.Severity{}
	if src.ListIssues != nil {
		for _, i := range src.ListIssues() {
			if prev, ok := highest[i.ServiceQN]; i.Status == "open" && (!ok || issue.Rank(i.Severity) > issue.Rank(prev)) {
				highest[i.ServiceQN] = i.Severity
			}
		}
	}
	var rows []row
	now := time.Now().UTC()
	for _, svc := range catalog {
		up := append([]string{}, graph.up[svc.QN]...)
		down := append([]string{}, graph.down[svc.QN]...)
		dependents := len(down)
		if reported, err := strconv.Atoi(fmt.Sprint(svc.Attrs["dependents"])); err == nil {
			dependents = max(dependents, reported)
		}
		r := row{"qn": svc.QN, "description": svc.Content, "last_seen": now,
			"upstream": up, "downstream": down, "dependents": dependents}
		addService(r, svc)
		if ns, ok := svc.Attrs["namespace"].(string); ok {
			r["namespace"] = ns
		}
		if sev, ok := highest[svc.QN]; ok {
			r["severity"] = string(sev)
		}
		rows = append(rows, r)
	}
	out, err := services.selectPage(rows, f)
	return nil, out, err
}

func eventTime(e *eventsv1.Event) time.Time {
	if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
		return e.Series.LastObservedTime.UTC()
	}
	if !e.DeprecatedLastTimestamp.IsZero() {
		return e.DeprecatedLastTimestamp.UTC()
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.UTC()
	}
	return e.CreationTimestamp.UTC()
}

func (src Sources) getEvents(ctx context.Context, _ *sdk.CallToolRequest, args eventArgs) (*sdk.CallToolResult, page, error) {
	if src.ListEvents == nil {
		return nil, page{}, errors.New("Event informer unavailable")
	}
	list, err := src.ListEvents()
	if err != nil {
		return nil, page{}, err
	}
	catalog := map[string][]xray.Service{}
	if src.XRay != nil && len(list) > 0 {
		nodes, err := src.catalog(ctx)
		if err != nil {
			return nil, page{}, err
		}
		for _, svc := range nodes {
			catalog[svc.Title] = append(catalog[svc.Title], svc)
		}
	} else if src.XRay == nil && (args.Service != "" || args.Tier != nil || args.Team != "" || args.Domain != "" || args.MinBlast != nil || args.MaxBlast != nil) {
		return nil, page{}, errors.New("service filters require the X-Ray upstream")
	}
	var rows []row
	for _, e := range list {
		if args.UID != "" && args.UID != string(e.UID) || args.Reason != "" && args.Reason != e.Reason {
			continue
		}
		r := row{
			"uid": string(e.UID), "event_name": e.Name, "namespace": e.Namespace,
			"type": e.Type, "reason": e.Reason, "object": e.Regarding.Name, "kind": e.Regarding.Kind,
			"note": e.Note, "count": int(controller.EventCount(e)), "last_seen": eventTime(e),
		}
		switch e.Type {
		case "Warning":
			r["severity"] = "warning"
		case "Normal":
			r["severity"] = "info"
		}
		for _, name := range xray.ServiceNames(e.Regarding.Kind, e.Regarding.Name) {
			nodes := catalog[name]
			if len(nodes) == 0 {
				continue
			}
			if len(nodes) == 1 {
				svc := nodes[0]
				if ns, _ := svc.Attrs["namespace"].(string); ns == "" || ns == e.Regarding.Namespace {
					addService(r, svc)
				}
			}
			break
		}
		rows = append(rows, r)
	}
	out, err := events.selectPage(rows, args.Filters)
	return nil, out, err
}
