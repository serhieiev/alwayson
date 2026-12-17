package durable

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"
	"k8s.io/apimachinery/pkg/util/validation"
)

type statusArgs struct {
	DelayMinutes int    `json:"delay_minutes" jsonschema:"whole minutes from now (1 to 1440)"`
	Namespace    string `json:"namespace,omitempty" jsonschema:"Kubernetes namespace (default: default)"`
	Deployment   string `json:"deployment,omitempty" jsonschema:"Deployment name (default: demo-web)"`
}

// Store the deadline with the request. A late worker must not start a new wait.
type statusRequest struct {
	Namespace, Deployment string
	RequestedAt, DueAt    time.Time
}

func (l *Leader) scheduleStatus(ctx context.Context, args map[string]any) (map[string]any, error) {
	var a statusArgs
	data, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, err
	}
	if a.Namespace == "" {
		a.Namespace = "default"
	}
	if a.Deployment == "" {
		a.Deployment = "demo-web"
	}
	if a.DelayMinutes < 1 || a.DelayMinutes > 1440 || len(validation.IsDNS1123Label(a.Namespace)) > 0 || len(validation.IsDNS1123Subdomain(a.Deployment)) > 0 {
		return nil, errors.New("expected a namespace, a Deployment name and 1–1440 whole minutes")
	}
	c, err := l.conn()
	if err != nil {
		return nil, err
	}
	if l.o.MatrixURL == "" {
		return nil, errors.New("status delivery requires the Alwayson Matrix room")
	}
	now := time.Now().UTC()
	req := statusRequest{a.Namespace, a.Deployment, now, now.Add(time.Duration(a.DelayMinutes) * time.Minute)}
	id := "status-" + rand.Text()
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: id, TaskQueue: LeaderQueue}, StatusWorkflow, req)
	if err != nil {
		return nil, fmt.Errorf("could not confirm workflow %s: %w", id, err)
	}
	return map[string]any{"workflow_id": run.GetID(), "run_id": run.GetRunID(), "requested_at": now.Format(time.RFC3339Nano), "due_at": req.DueAt.Format(time.RFC3339Nano), "target": a.Namespace + "/Deployment/" + a.Deployment}, nil
}

// StatusWorkflow performs no Kubernetes or Matrix I/O on the workflow thread.
func StatusWorkflow(ctx workflow.Context, req statusRequest) (string, error) {
	if delay := req.DueAt.Sub(workflow.Now(ctx)); delay > 0 {
		if err := workflow.Sleep(ctx, delay); err != nil {
			return "", err
		}
	}
	var health Health
	obj := "Deployment/" + req.Deployment
	checkErr := workflow.ExecuteActivity(chatCtx(ctx), leaderActs.Check, req.Namespace, obj).Get(ctx, &health)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	observed := workflow.Now(ctx).UTC()
	state := "unknown"
	switch {
	case checkErr != nil:
		health.Detail = "Kubernetes read failed after retries"
	case health.Known && health.Healthy:
		state = "ready"
	case health.Known:
		state = "not ready"
	}
	id := workflow.GetInfo(ctx).WorkflowExecution.ID
	report := fmt.Sprintf("Status %s · %s/%s · %s. %s. Due %s, checked %s.", id, req.Namespace, obj, state, health.Detail, req.DueAt.UTC().Format(time.RFC3339Nano), observed.Format(time.RFC3339Nano))
	var room string
	if err := workflow.ExecuteActivity(chatCtx(ctx), leaderActs.OpenRoom, teamRoom, "alwayson team").Get(ctx, &room); err != nil {
		return "", err
	}
	if room == "" {
		return "", errors.New("status delivery unavailable")
	}
	if err := workflow.ExecuteActivity(chatCtx(ctx), leaderActs.Post, room, leaderUser, report).Get(ctx, nil); err != nil {
		return "", err
	}
	remember(ctx, "status", req.Namespace+"/"+obj, report)
	return report, checkErr
}
