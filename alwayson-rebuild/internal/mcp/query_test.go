package mcp

import (
	"testing"
	"time"

	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/xray"
)

func TestIssueQueryReadsStoredStatusAndComposesFilters(t *testing.T) {
	var store issue.Store
	svc := xray.Service{Title: "lab-checkout", QN: "lab//catalog::lab-checkout", Attrs: map[string]any{"tier": "2", "team": "lab-platform", "blast_radius": "0.35"}}
	key := issue.Key{ServiceQN: svc.QN, Object: "lab-checkout-42", Reason: "FailedScheduling"}
	store.OpenOrAppend(key, issue.Observation{UID: "event-42", Count: 1}, issue.Warning, svc)
	// A repeated notification updates the same issue and the UID/count projection.
	store.OpenOrAppend(key, issue.Observation{UID: "event-42", Count: 3}, issue.Warning, svc)
	records := store.List()
	closed := records[0]
	closed.Status, closed.ID = "closed", "iss-historical"
	closed.LastSeen = closed.LastSeen.Add(-24 * time.Hour)
	src := Sources{ListIssues: func() []issue.Record { return append(records, closed) }}
	result, err := src.Review(t.Context(), "get_issues", map[string]any{"issue_id": closed.ID, "status": "any"})
	if err != nil {
		t.Fatal(err)
	}
	if p := result.(page); p.Total != 1 || p.Items[0]["issue_id"] != closed.ID {
		t.Fatalf("issue opened from chat: %+v", p)
	}
	tier := 2
	blast := 0.35
	args := issueArgs{Filters: Filters{Service: "lab-checkout", Severity: "warning", Tier: &tier, Team: "lab-platform", MinBlast: &blast, MaxBlast: &blast, Since: "1h", Fields: []string{"issue_id", "event_uid", "count"}}}
	_, p, err := src.getIssues(t.Context(), nil, args)
	if err != nil || p.Total != 1 || len(p.Items[0]) != 3 || p.Items[0]["event_uid"] != "event-42" || p.Items[0]["count"] != 3 || p.Items[0]["issue_id"] != "iss-1" {
		t.Fatalf("open projection: %+v %v", p, err)
	}
	args.Status = "closed"
	_, p, err = src.getIssues(t.Context(), nil, args)
	if err != nil || p.Total != 0 {
		t.Fatalf("time window: %+v %v", p, err)
	}
	args.Since = ""
	_, p, err = src.getIssues(t.Context(), nil, args)
	if err != nil || p.Total != 1 || p.Items[0]["issue_id"] != "iss-historical" {
		t.Fatalf("closed query: %+v %v", p, err)
	}
	args.Status, args.Sort, args.Limit = "any", "last_seen:asc", 1
	_, p, err = src.getIssues(t.Context(), nil, args)
	if err != nil || p.Total != 2 || p.NextOffset != 1 || p.Items[0]["issue_id"] != "iss-historical" {
		t.Fatalf("first page: %+v %v", p, err)
	}
	args.Offset = p.NextOffset
	_, p, err = src.getIssues(t.Context(), nil, args)
	if err != nil || p.NextOffset != 0 || p.Items[0]["issue_id"] != "iss-1" {
		t.Fatalf("second page: %+v %v", p, err)
	}
}

func TestInvalidQueryOnEmptyCollection(t *testing.T) {
	for _, f := range []Filters{{Sort: "not_a_field:desc"}, {Fields: []string{"secret"}}, {Date: "yesterday"}, {Offset: -1}, {Until: "never"}} {
		if _, err := events.selectPage(nil, f); err == nil {
			t.Errorf("accepted %+v", f)
		}
	}
}
