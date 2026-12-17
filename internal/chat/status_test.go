package chat

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/triageagent-dev/alwayson/internal/llm"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
)

type statusTools struct {
	calls int
	err   error
	args  map[string]any
}

func (*statusTools) Specs() []mcpserver.ToolSpec {
	return []mcpserver.ToolSpec{{Name: "schedule_status"}}
}
func (s *statusTools) Call(_ context.Context, name string, args map[string]any) (map[string]any, error) {
	s.calls++
	s.args = args
	return map[string]any{"target": "default/Deployment/demo-web", "workflow_id": "status-test", "run_id": "my-run", "due_at": "12:05Z"}, s.err
}

func TestStatusCommand(t *testing.T) {
	for _, fail := range []error{nil, errors.New("Temporal offline")} {
		tools := &statusTools{err: fail}
		engine := Engine{Tools: tools}
		var events []Event
		err := engine.Run(t.Context(), []Message{{Role: "user", Text: "status in 5 minutes"}}, func(ev Event) { events = append(events, ev) })
		require.ErrorIs(t, err, fail)
		require.Equal(t, 1, tools.calls)
		require.Equal(t, 5, tools.args["delay_minutes"])
		require.Equal(t, "schedule_status", events[0].Tool)
		if fail != nil {
			require.Len(t, events, 2)
			require.Equal(t, "error", events[1].Type)
		} else {
			require.Contains(t, events[1].Text, "status-test")
			require.Contains(t, events[1].Text, "12:05Z")
			require.Equal(t, "done", events[2].Type)
		}
	}
}

func TestDeploymentStatusThroughModel(t *testing.T) {
	args := map[string]any{"namespace": "other", "deployment": "api", "delay_minutes": 8.0}
	model := &fakeLLM{resps: []llm.Response{
		{Calls: []llm.ToolCall{{Name: "schedule_status", Args: args, ID: "1"}}},
		{Text: "scheduled"},
	}}
	tools := &statusTools{}
	engine := Engine{LLM: model, Tools: tools}
	err := engine.Run(t.Context(), []Message{{Role: "user", Text: "Check the api deployment in other in eight minutes."}}, func(Event) {})
	require.NoError(t, err)
	require.Equal(t, 1, tools.calls)
	require.Equal(t, args, tools.args)
	require.Equal(t, "schedule_status", model.reqs[0].Tools[0].Name)
	last := model.reqs[1].Turns
	require.Equal(t, "status-test", last[len(last)-1].Results[0].Response["workflow_id"])
}
