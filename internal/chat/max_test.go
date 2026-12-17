package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/triageagent-dev/alwayson/internal/llm"
	scheduler "github.com/triageagent-dev/alwayson/internal/max"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func maxFixture(t *testing.T) (*MAXTools, *fake.Clientset, *scheduler.Owner) {
	t.Helper()
	owner := scheduler.Owner{Atespace: "default", Task: "alwayson", TaskUID: "task-1", ActorUID: "actor-1"}
	client := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "local"}})
	reports, err := scheduler.NewReportExecutor(t.Context(), client, func(context.Context) (scheduler.Owner, error) { return owner, nil })
	if err != nil {
		t.Fatal(err)
	}
	state := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "alwayson", Name: "work", ResourceVersion: "1"}})
	store, err := scheduler.NewConfigMapStore(state.CoreV1().ConfigMaps("alwayson"), "work")
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMAXTools(store, reports)
	if err != nil {
		t.Fatal(err)
	}
	return m, client, &owner
}

// The scripted model checks the exact user text and the Gemini declarations,
// then bases its second turn on the actual function response.
type reportModel struct {
	t      *testing.T
	prompt string
	call   llm.ToolCall
	result map[string]any
}

func (f *reportModel) Generate(_ context.Context, r llm.Request) (llm.Response, error) {
	last := r.Turns[len(r.Turns)-1]
	if last.Role == "user" {
		if last.Text != f.prompt || !strings.Contains(r.System, scheduleReport) {
			f.t.Fatal("wrong request")
		}
		offered := map[string]bool{}
		for _, d := range r.Tools {
			if isMAXTool(d.Name) {
				schema := llm.GeminiSchema(d.Schema).(map[string]any)
				props := schema["properties"].(map[string]any)
				key := "work_id"
				if d.Name == scheduleReport {
					key = "delay_minutes"
				}
				if len(props) != 1 || props[key] == nil || offered[d.Name] {
					f.t.Fatalf("invalid declaration %s", d.Name)
				}
				offered[d.Name] = true
			}
		}
		if len(offered) != 4 || !offered[f.call.Name] {
			f.t.Fatalf("tools: %v", offered)
		}
		return llm.Response{Calls: []llm.ToolCall{f.call}}, nil
	}
	if last.Role != "tool" || len(last.Results) != 1 || last.Results[0].Name != f.call.Name || last.Results[0].ID != f.call.ID {
		f.t.Fatal("model did not receive correlated tool result")
	}
	f.result = last.Results[0].Response
	return llm.Response{Text: fmt.Sprintf("%s %s due %s", f.result["work_id"], f.result["phase"], f.result["due_at"])}, nil
}

func askMAX(t *testing.T, m *MAXTools, prompt, name string, args map[string]any) map[string]any {
	t.Helper()
	model := &reportModel{t: t, prompt: prompt, call: llm.ToolCall{ID: "model-call", Name: name, Args: args}}
	e := &Engine{LLM: model, Model: "fake", MAX: m, Tools: &fakeTools{}}
	var events []Event
	ctx, cancel := context.WithCancel(t.Context())
	err := e.Run(ctx, []Message{{Role: "user", Text: prompt}}, func(ev Event) { events = append(events, ev) })
	cancel() // disconnect immediately, before the report becomes due
	if err != nil || len(events) != 3 || events[0].Type != "tool" || events[0].Tool != name || events[1].Type != "text" || events[2].Type != "done" {
		t.Fatalf("unexpected chat stream: %v %v", events, err)
	}
	if model.result["error"] != nil || !strings.Contains(events[1].Text, model.result["work_id"].(string)) {
		t.Fatalf("tool failure: %v", model.result)
	}
	return model.result
}

func TestMAXFiveMinuteChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, client, _ := maxFixture(t)
		lifetime, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- m.Run(lifetime) }()
		defer func() {
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		w := askMAX(t, m, "cluster report in 5 min", scheduleReport, map[string]any{"delay_minutes": float64(5)})
		id := w["work_id"].(string)
		if !strings.HasPrefix(id, "report-") || w["requested_at"] != "2000-01-01T00:00:00Z" || w["due_at"] != "2000-01-01T00:05:00Z" || w["phase"] != "Pending" {
			t.Fatal(w)
		}
		ref := map[string]any{"work_id": id}
		time.Sleep(5*time.Minute - time.Nanosecond)
		synctest.Wait()
		before := askMAX(t, m, "status "+id, getWork, ref)
		if before["phase"] != "Pending" || len(client.Actions()) != 0 {
			t.Fatal(before)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		after := askMAX(t, m, "show report "+id, getReport, ref)
		out := after["report"].(map[string]any)
		if out["id"] != id || out["nodes"] != float64(1) || after["phase"] != "Succeeded" || after["started_at"] != w["due_at"] || len(client.Actions()) != 3 {
			t.Fatal(after)
		}
		t.Logf("fake model work=%s request=%s due=%s started=%s phase=%s reads=%d", id, w["requested_at"], w["due_at"], after["started_at"], after["phase"], len(client.Actions()))
	})
}

func TestMAXChatCancel(t *testing.T) {
	m, _, _ := maxFixture(t)
	w := askMAX(t, m, "cluster report in 5 min", scheduleReport, map[string]any{"delay_minutes": 5})
	id := w["work_id"].(string)
	result := askMAX(t, m, "cancel "+id, cancelWork, map[string]any{"work_id": id})
	if result["phase"] != "Cancelled" {
		t.Fatal(result)
	}
}

func TestMAXInputAndOwnership(t *testing.T) {
	m, _, o := maxFixture(t)
	for _, args := range []map[string]any{
		{}, {"delay_minutes": 0}, {"delay_minutes": -1}, {"delay_minutes": 0.5}, {"delay_minutes": 1e16},
		{"delay_minutes": "5"}, {"delay_minutes": 5, "owner": "foreign"}, {"delay_minutes": 5, "work_id": "chosen"},
	} {
		if m.call(t.Context(), "r", scheduleReport, args)["error"] == nil {
			t.Fatal(args)
		}
	}
	args := map[string]any{"delay_minutes": 5}
	first := m.call(t.Context(), "r", scheduleReport, args)
	second := m.call(t.Context(), "r", scheduleReport, args)
	if first["work_id"] != "r" || second["due_at"] != first["due_at"] {
		t.Fatal(first, second)
	}
	if m.call(t.Context(), "r", scheduleReport, map[string]any{"delay_minutes": 6})["error"] == nil {
		t.Fatal("changed original deadline")
	}
	if m.call(t.Context(), "r", cancelWork, map[string]any{"work_id": "r", "actor": "x"})["error"] == nil {
		t.Fatal("accepted forged actor")
	}
	o.ActorUID = "replacement"
	for _, name := range []string{scheduleReport, getWork, cancelWork, getReport} {
		fields := map[string]any{"work_id": "r"}
		if name == scheduleReport {
			fields = args
		}
		if m.call(t.Context(), "new", name, fields)["error"] == nil {
			t.Fatal(name)
		}
	}
}

func TestMAXOptInTextOnly(t *testing.T) {
	m, _, _ := maxFixture(t)
	for _, enabled := range []*MAXTools{nil, m} {
		e := &Engine{MAX: enabled, Tools: &fakeTools{}}
		for _, d := range e.ToolDecls() {
			if isMAXTool(d.Name) {
				t.Fatal("MAX exposed to voice")
			}
		}
		if enabled == nil {
			model := &fakeLLM{resps: []llm.Response{{Text: "ok"}}}
			e.LLM = model
			if err := e.Run(t.Context(), []Message{{Role: "user", Text: "hello"}}, func(Event) {}); err != nil {
				t.Fatal(err)
			}
			for _, d := range model.reqs[0].Tools {
				if isMAXTool(d.Name) {
					t.Fatal("MAX enabled by default")
				}
			}
		}
	}
}
