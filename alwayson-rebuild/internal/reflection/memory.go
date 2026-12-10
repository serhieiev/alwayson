// Package reflection runs workspace health reviews using the page 9 tools.
package reflection

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"alwayson-rebuild/internal/xray"
)

type Memory struct {
	Caller            xray.ToolCaller
	Server, Workspace string
}

type Prompt struct {
	Memory    Memory
	Key, Seed string
	TTL       time.Duration
	node      xray.Service
	loaded    time.Time
}

// Load is called serially at startup and by the single reflection worker.
func (p *Prompt) Load(ctx context.Context) (xray.Service, error) {
	if p.node.QN != "" && time.Since(p.loaded) < p.TTL {
		return p.node, nil
	}
	key := "prompt:" + p.Key
	read := func() (xray.Service, error) {
		notes, err := xray.Notes(ctx, p.Memory.Caller, p.Memory.Server, key, "memory_key="+key, 2)
		if err != nil {
			return xray.Service{}, err
		}
		if len(notes) == 0 {
			return xray.Service{}, nil
		}
		if len(notes) != 1 {
			return xray.Service{}, fmt.Errorf("multiple X-Ray notes for %s", key)
		}
		n := notes[0]
		if n.Attrs["memory_key"] != key || n.Attrs["type"] != "prompt" || n.Attrs["workspace"] != "global" || strings.TrimSpace(n.Content) == "" {
			return xray.Service{}, fmt.Errorf("invalid X-Ray prompt note for %s", key)
		}
		return n, nil
	}
	n, err := read()
	if err != nil {
		return n, err
	}
	if n.QN == "" {
		if p.Seed == "" {
			return n, fmt.Errorf("%s is missing from X-Ray; supply --reflection-prompt-seed", key)
		}
		data, err := os.ReadFile(p.Seed)
		if err != nil {
			return n, err
		}
		seed := strings.TrimSpace(string(data))
		if seed == "" {
			return n, errors.New("empty reflection prompt seed")
		}
		err = xray.Remember(ctx, p.Memory.Caller, p.Memory.Server, "System prompt "+p.Key, seed, "never", map[string]string{"type": "prompt", "workspace": "global", "memory_key": key})
		if err != nil {
			return n, err
		}
		n, err = read()
		if err != nil {
			return n, err
		}
		if n.QN == "" || strings.TrimSpace(n.Content) != seed {
			return n, errors.New("seeded prompt could not be verified in X-Ray")
		}
	}
	p.node, p.loaded = n, time.Now()
	return n, nil
}

type Health struct {
	Workspace    string `json:"workspace"`
	Summary      string `json:"summary"`
	At           string `json:"at"`
	Trigger      string `json:"trigger"`
	Model        string `json:"model"`
	PromptQN     string `json:"prompt_qn"`
	NoteQN       string `json:"note_qn"`
	Fingerprint  string `json:"fingerprint,omitempty"`
	IssueVersion string `json:"issue_version,omitempty"`
}

func (m Memory) Health(ctx context.Context) ([]Health, error) {
	key := "health:" + m.Workspace
	notes, err := xray.Notes(ctx, m.Caller, m.Server, key, "memory_key="+key, 1)
	if err != nil {
		return nil, err
	}
	result := []Health{}
	for _, n := range notes {
		if n.Attrs["workspace"] != m.Workspace || n.Attrs["type"] != "health" || n.Attrs["memory_key"] != key {
			return nil, errors.New("invalid X-Ray workspace health record")
		}
		attr := func(k string) string { s, _ := n.Attrs[k].(string); return s }
		result = append(result, Health{Workspace: m.Workspace, Summary: n.Content, At: attr("at"), Trigger: attr("trigger"), Model: attr("model"), PromptQN: attr("prompt_qn"), NoteQN: n.QN, Fingerprint: attr("fingerprint"), IssueVersion: attr("issue_version")})
	}
	return result, nil
}

func (m Memory) recall(ctx context.Context, query string) ([]string, error) {
	notes, err := xray.Notes(ctx, m.Caller, m.Server, query, "reflection_workspace="+m.Workspace, 10)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range notes {
		if n.Attrs["workspace"] == m.Workspace && n.Attrs["type"] == "reflection" {
			out = append(out, n.Content)
		}
	}
	return out, nil
}

func (m Memory) apply(ctx context.Context, out submission, trigger, model, qn, fingerprint, issueVersion string) error {
	for _, statement := range out.Memory {
		key := fmt.Sprintf("reflection:%s:%x", m.Workspace, sha256.Sum256([]byte(statement)))
		notes, err := xray.Notes(ctx, m.Caller, m.Server, key, "memory_key="+key, 1)
		if err != nil {
			return err
		}
		if len(notes) > 0 && notes[0].Attrs["memory_key"] == key && notes[0].Content == statement {
			continue
		}
		err = xray.Remember(ctx, m.Caller, m.Server, "Reflection for "+m.Workspace, statement, "30d", map[string]string{"type": "reflection", "workspace": m.Workspace, "reflection_workspace": m.Workspace, "memory_key": key})
		if err != nil {
			return err
		}
	}
	return xray.Remember(ctx, m.Caller, m.Server, "Health for "+m.Workspace, out.Summary, "7d", map[string]string{
		"workspace": m.Workspace, "type": "health", "memory_key": "health:" + m.Workspace, "trigger": trigger, "model": model, "prompt_qn": qn, "fingerprint": fingerprint, "issue_version": issueVersion,
	})
}
