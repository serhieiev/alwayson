package durable

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

func TestStatusTakesFreshReading(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	e := suite.NewTestWorkflowEnvironment()
	e.RegisterActivity(&LeaderActivities{})
	start := e.Now()
	due := start.Add(5 * time.Minute)
	var checked time.Time
	var posted string
	e.OnActivity(leaderActs.Check, mock.Anything, "default", "Deployment/demo-web").Return(func(context.Context, string, string) (Health, error) {
		checked = e.Now()
		return Health{Known: true, Healthy: !checked.Before(due), Detail: "new sample"}, nil
	}).Once()
	e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, "alwayson team").Return("!room", nil).Once()
	e.OnActivity(leaderActs.Post, mock.Anything, "!room", leaderUser, mock.Anything).Return(func(_ context.Context, _, _, text string) error { posted = text; return nil }).Once()
	e.OnActivity(leaderActs.Remember, mock.Anything, "status", "default/Deployment/demo-web", mock.Anything, mock.Anything).Return(nil).Once()
	e.ExecuteWorkflow(StatusWorkflow, statusRequest{"default", "demo-web", start, due})
	require.NoError(t, e.GetWorkflowError())
	var out string
	require.NoError(t, e.GetWorkflowResult(&out))
	require.Equal(t, 5*time.Minute, checked.Sub(start))
	require.Equal(t, out, posted)
	require.Contains(t, posted, "· ready. new sample")
	e.AssertExpectations(t)
}

func TestStatusCancelledBeforeDeadline(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	e := suite.NewTestWorkflowEnvironment()
	e.RegisterDelayedCallback(e.CancelWorkflow, time.Minute)
	e.ExecuteWorkflow(StatusWorkflow, statusRequest{"default", "demo-web", e.Now(), e.Now().Add(5 * time.Minute)})
	require.True(t, temporal.IsCanceledError(e.GetWorkflowError()))
	e.AssertActivityNotCalled(t, "Check", mock.Anything, mock.Anything, mock.Anything)
}

func TestStatusToolRejectsInvalidInput(t *testing.T) {
	runner := (&Leader{}).Tools(nil)
	for _, args := range []map[string]any{{}, {"delay_minutes": 0}, {"delay_minutes": -1}, {"delay_minutes": 1.5}, {"delay_minutes": 1441}, {"delay_minutes": 5, "deployment": "../secret"}, {"delay_minutes": 5, "namespace": "a/b"}} {
		out, err := runner.Call(t.Context(), "schedule_status", args)
		require.Nil(t, out)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNotReady)
	}
	_, err := runner.Call(t.Context(), "schedule_status", map[string]any{"delay_minutes": 5.0})
	require.ErrorIs(t, err, ErrNotReady)
}

// A worker returning from an outage should read immediately, including when
// Kubernetes cannot give a definitive answer. Failed delivery must be visible.
func TestStatusOverdue(t *testing.T) {
	for _, tc := range []struct {
		name              string
		health            Health
		checkErr, postErr error
		want              string
	}{
		{"not ready", Health{Known: true, Detail: "0 of 1 ready"}, nil, nil, "· not ready. 0 of 1 ready"},
		{"unknown", Health{Detail: "object is not there"}, nil, nil, "· unknown. object is not there"},
		{"read failed", Health{}, temporal.NewNonRetryableApplicationError("internal detail", "denied", nil), nil, "· unknown. Kubernetes read failed"},
		{"delivery failed", Health{Known: true, Healthy: true}, nil, temporal.NewNonRetryableApplicationError("room unavailable", "unavailable", nil), "· ready."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			e := suite.NewTestWorkflowEnvironment()
			e.RegisterActivity(&LeaderActivities{})
			start := e.Now()
			e.OnActivity(leaderActs.Check, mock.Anything, "other", "Deployment/api").Return(tc.health, tc.checkErr).Once()
			e.OnActivity(leaderActs.OpenRoom, mock.Anything, teamRoom, "alwayson team").Return("!room", nil).Once()
			var posted string
			e.OnActivity(leaderActs.Post, mock.Anything, "!room", leaderUser, mock.Anything).Return(func(_ context.Context, _, _, text string) error {
				posted = text
				return tc.postErr
			}).Once()
			e.ExecuteWorkflow(StatusWorkflow, statusRequest{"other", "api", start.Add(-6 * time.Minute), start.Add(-time.Minute)})
			if tc.checkErr != nil || tc.postErr != nil {
				require.Error(t, e.GetWorkflowError())
			} else {
				require.NoError(t, e.GetWorkflowError())
			}
			require.Equal(t, start, e.Now())
			require.Contains(t, posted, tc.want)
			require.NotContains(t, posted, "internal detail")
			e.AssertExpectations(t)
		})
	}
}
