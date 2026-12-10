package mcp

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"alwayson-rebuild/internal/issue"
)

type Filters struct {
	Service  string   `json:"service,omitempty" jsonschema:"Exact catalog service name"`
	Team     string   `json:"team,omitempty"`
	Domain   string   `json:"domain,omitempty"`
	Tier     *int     `json:"tier,omitempty"`
	Severity string   `json:"severity,omitempty" jsonschema:"info or warning or critical"`
	MinBlast *float64 `json:"min_blast_radius,omitempty"`
	MaxBlast *float64 `json:"max_blast_radius,omitempty"`
	Since    string   `json:"since,omitempty" jsonschema:"Inclusive last_seen lower bound as RFC3339 or elapsed duration such as 1h"`
	Until    string   `json:"until,omitempty" jsonschema:"Inclusive last_seen upper bound as RFC3339 or elapsed duration"`
	Date     string   `json:"date,omitempty" jsonschema:"UTC calendar day YYYY-MM-DD"`
	Sort     string   `json:"sort,omitempty" jsonschema:"One field:asc or field:desc. Default last_seen:desc."`
	Limit    int      `json:"limit,omitempty" jsonschema:"Page size from 1 through 1000. Default 50."`
	Offset   int      `json:"offset,omitempty"`
	Fields   []string `json:"fields,omitempty" jsonschema:"Return only these fields after filtering and paging"`
}

type row map[string]any
type page struct {
	Items      []row `json:"items"`
	Total      int   `json:"total"`
	NextOffset int   `json:"next_offset,omitempty"`
}

type collection struct {
	fields []string
	id     string
}

var commonFields = strings.Fields("service team domain tier severity blast_radius last_seen")

func columns(id, extra string) collection {
	return collection{append(slices.Clone(commonFields), strings.Fields(extra)...), id}
}

var (
	issues   = columns("issue_id", "issue_id status reason object event_uid event_name count observations starting_severity verdict fallback")
	events   = columns("uid", "uid event_name namespace type reason object kind note count")
	services = columns("qn", "qn namespace description upstream downstream dependents")
)

func timeBound(raw string, now time.Time) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return time.Time{}, fmt.Errorf("invalid time bound %q", raw)
	}
	return now.Add(-d), nil
}

func (c collection) selectPage(rows []row, f Filters) (page, error) {
	var out page
	now := time.Now()
	start, err := timeBound(f.Since, now)
	if err != nil {
		return out, err
	}
	end, err := timeBound(f.Until, now)
	if err != nil {
		return out, err
	}
	if !end.IsZero() && start.After(end) {
		return out, fmt.Errorf("since exceeds until")
	}
	var day time.Time
	if f.Date != "" {
		day, err = time.Parse(time.DateOnly, f.Date)
		if err != nil {
			return out, fmt.Errorf("date must be YYYY-MM-DD")
		}
	}
	if f.Severity != "" {
		s, ok := issue.ParseSeverity(f.Severity)
		if !ok {
			return out, fmt.Errorf("unknown severity %q", f.Severity)
		}
		f.Severity = string(s)
	}
	for _, v := range []*float64{f.MinBlast, f.MaxBlast} {
		if v != nil && (*v < 0 || *v > 1) {
			return out, fmt.Errorf("blast radius must be between 0 and 1")
		}
	}
	if f.MinBlast != nil && f.MaxBlast != nil && *f.MinBlast > *f.MaxBlast {
		return out, fmt.Errorf("minimum blast exceeds maximum")
	}
	if f.Offset < 0 || f.Limit < 0 || f.Limit > 1000 {
		return out, fmt.Errorf("invalid offset or limit")
	}
	if f.Limit == 0 {
		f.Limit = 50
	}
	for _, field := range f.Fields {
		if !slices.Contains(c.fields, field) {
			return out, fmt.Errorf("unknown field %q", field)
		}
	}
	if f.Sort == "" {
		f.Sort = "last_seen:desc"
	}
	key, order, _ := strings.Cut(f.Sort, ":")
	if key == "upstream" || key == "downstream" || !slices.Contains(c.fields, key) || (order != "asc" && order != "desc") {
		return out, fmt.Errorf("invalid sort %q (use field:asc or field:desc)", f.Sort)
	}

	matched := make([]row, 0, len(rows))
	for _, r := range rows {
		if (f.Service != "" && r["service"] != f.Service) ||
			(f.Team != "" && r["team"] != f.Team) ||
			(f.Domain != "" && r["domain"] != f.Domain) ||
			(f.Severity != "" && r["severity"] != f.Severity) ||
			(f.Tier != nil && r["tier"] != *f.Tier) {
			continue
		}
		blast, known := r["blast_radius"].(float64)
		if f.MinBlast != nil && (!known || blast < *f.MinBlast) || f.MaxBlast != nil && (!known || blast > *f.MaxBlast) {
			continue
		}
		t, _ := r["last_seen"].(time.Time)
		if !start.IsZero() && t.Before(start) || !end.IsZero() && (t.IsZero() || t.After(end)) {
			continue
		}
		if !day.IsZero() && (t.Before(day) || !t.Before(day.Add(24*time.Hour))) {
			continue
		}
		matched = append(matched, r)
	}
	slices.SortFunc(matched, func(a, b row) int {
		v := compare(key, a[key], b[key])
		if order == "desc" {
			v = -v
		}
		if v == 0 {
			return strings.Compare(a[c.id].(string), b[c.id].(string))
		}
		return v
	})
	out.Total = len(matched)
	from := min(f.Offset, out.Total)
	to := from + min(f.Limit, out.Total-from)
	out.Items = matched[from:to]
	if to < out.Total {
		out.NextOffset = to
	}
	if len(f.Fields) > 0 {
		for i, r := range out.Items {
			projected := row{}
			for _, k := range f.Fields {
				if v, ok := r[k]; ok {
					projected[k] = v
				}
			}
			out.Items[i] = projected
		}
	}
	return out, nil
}

func compare(field string, a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	switch v := a.(type) {
	case time.Time:
		return v.Compare(b.(time.Time))
	case int:
		return cmp.Compare(v, b.(int))
	case float64:
		return cmp.Compare(v, b.(float64))
	case string:
		if field == "severity" || field == "starting_severity" {
			return cmp.Compare(issue.Rank(issue.Severity(v)), issue.Rank(issue.Severity(b.(string))))
		}
		return strings.Compare(v, b.(string))
	default:
		panic("unexpected query field type")
	}
}
