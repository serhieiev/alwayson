package reflection

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"alwayson-rebuild/internal/issue"
)

type OpenIssue struct {
	ID       string         `json:"id"`
	Service  string         `json:"service"`
	Severity issue.Severity `json:"severity"`
}

type Facts struct {
	Open       []OpenIssue            `json:"open"`
	Counts     map[issue.Severity]int `json:"counts"`
	LastChange time.Time              `json:"last_change"`
}

func IssueFacts(rows []issue.Record) Facts {
	f := Facts{Open: []OpenIssue{}, Counts: map[issue.Severity]int{issue.Critical: 0, issue.Warning: 0, issue.Info: 0}}
	for _, r := range rows {
		if r.ChangedAt.After(f.LastChange) {
			f.LastChange = r.ChangedAt
		}
		if r.Status != "open" {
			continue
		}
		f.Open = append(f.Open, OpenIssue{r.ID, r.Service.Title, r.Severity})
		f.Counts[r.Severity]++
	}
	slices.SortFunc(f.Open, func(a, b OpenIssue) int { return cmp.Compare(a.ID, b.ID) })
	return f
}

func (f Facts) Version() string {
	b, _ := json.Marshal(f)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (f Facts) summary() string {
	if len(f.Open) == 0 {
		return "No open issues."
	}
	var parts []string
	for _, sev := range []issue.Severity{issue.Critical, issue.Warning, issue.Info} {
		n := f.Counts[sev]
		if n == 0 {
			continue
		}
		var examples []string
		for _, i := range f.Open {
			if i.Severity == sev && len(examples) < 3 {
				examples = append(examples, fmt.Sprintf("%s (%s)", i.Service, i.ID))
			}
		}
		noun := "issues"
		if n == 1 {
			noun = "issue"
		}
		parts = append(parts, fmt.Sprintf("%d open %s %s: %s", n, sev, noun, strings.Join(examples, ", ")))
	}
	return strings.Join(parts, "; ") + "."
}

var countedIssues = regexp.MustCompile(`\b(no|zero|one|two|three|four|five|six|seven|eight|nine|ten|[0-9]+) (?:open )?(?:(critical|warning|info) )?(?:open )?issues?\b`)
var healthyClaim = regexp.MustCompile(`\b(healthy|all clear|no problems|no incidents|without open issues)\b`)

func (f Facts) contradicts(summary string) bool {
	s := strings.ToLower(summary)
	if f.Counts[issue.Warning]+f.Counts[issue.Critical] > 0 && healthyClaim.MatchString(s) {
		return true
	}
	words := []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}
	for _, m := range countedIssues.FindAllStringSubmatch(s, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			n = max(0, slices.Index(words, m[1]))
		}
		want := len(f.Open)
		if m[2] != "" {
			want = f.Counts[issue.Severity(m[2])]
		}
		if n != want {
			return true
		}
	}
	return false
}
