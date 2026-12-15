package max

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func testPod(name string, phase corev1.PodPhase, ready bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "server", Env: []corev1.EnvVar{{Name: "EXAMPLE", Value: "private-fixture"}}}}},
		Status:     corev1.PodStatus{Phase: phase},
	}
	if ready {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func clusterFixture() *fake.Clientset {
	draining := testPod("terminating", corev1.PodRunning, true)
	now := metav1.Now()
	draining.DeletionTimestamp = &now
	starting := testPod("starting", corev1.PodRunning, false)
	starting.Status.ContainerStatuses = []corev1.ContainerStatus{{RestartCount: 3}}
	starting.Status.InitContainerStatuses = []corev1.ContainerStatus{{RestartCount: 1}}
	return fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "ready"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "unknown"}},
		testPod("serving", corev1.PodRunning, true), starting, draining,
		testPod("waiting", corev1.PodPending, false), testPod("done", corev1.PodSucceeded, false), testPod("failed", corev1.PodFailed, false),
		&eventsv1.Event{ObjectMeta: metav1.ObjectMeta{Name: "warning", Namespace: "app"}, Type: corev1.EventTypeWarning, Note: "private-fixture", Series: &eventsv1.EventSeries{Count: 7}},
		&eventsv1.Event{ObjectMeta: metav1.ObjectMeta{Name: "normal", Namespace: "app"}, Type: corev1.EventTypeNormal},
	)
}

func dueRequest() Request {
	now := time.Now().UTC()
	return Request{ID: "report-1", Owner: owner, RequestedAt: now.Add(-5 * time.Minute), DueAt: now}
}

func executor(t *testing.T, client *fake.Clientset, discover func(context.Context) (Owner, error)) *ReportExecutor {
	t.Helper()
	e, err := NewReportExecutor(t.Context(), client, discover)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAXScheduledClusterReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Separate clients make the report's read-only boundary observable.
		client := clusterFixture()
		e := executor(t, client, fixtureDiscovery(t, launch, description))
		c, err := New(e.Owner(), newStore(t, newClient()), e.Execute)
		if err != nil {
			t.Fatal(err)
		}
		defer start(t, c)()
		w := schedule(t, c)
		advance(5*time.Minute - time.Nanosecond)
		if len(client.Actions()) != 0 {
			t.Fatal("read cluster before deadline")
		}
		advance(time.Nanosecond)
		done := check(t, c, Succeeded, 1)
		out, err := e.Report(t.Context(), done.ReportRef)
		if err != nil || out.Request != w.Request || out.StartedAt != w.DueAt || out.CompletedAt != done.CompletedAt {
			t.Fatalf("report correlation failed: %+v %v", out, err)
		}
		if out.Nodes != 2 || out.ReadyNodes != 1 || !slices.Equal(out.UnreadyNodes, []string{"unknown"}) ||
			out.Pods != 6 || out.ReadyPods != 1 || out.SucceededPods != 1 || out.PendingPods != 1 ||
			out.FailedPods != 1 || out.TerminatingPods != 1 || out.ContainerRestarts != 4 || out.WarningObjects != 1 ||
			!slices.Equal(out.UnreadyPods, []string{"app/failed", "app/starting", "app/waiting"}) {
			t.Fatalf("wrong cluster snapshot: %+v", out)
		}
		raw, err := json.Marshal(out)
		if err != nil || strings.Contains(string(raw), "private-fixture") {
			t.Fatal("report serialization or redaction failed")
		}
		t.Logf("synthetic report %s %s", done.ReportRef, raw)
		out.UnreadyPods[0] = "changed"
		again, err := e.Report(t.Context(), done.ReportRef)
		if err != nil || again.UnreadyPods[0] != "app/failed" {
			t.Fatal("cached report mutated")
		}
		ref, err := e.Execute(t.Context(), w.Request)
		if err != nil || ref != done.ReportRef {
			t.Fatal("retry changed report reference")
		}
		changed := w.Request
		changed.RequestedAt = changed.RequestedAt.Add(-time.Second)
		if _, err := e.Execute(t.Context(), changed); !errors.Is(err, ErrIDReuse) {
			t.Fatal(err)
		}
		var calls []string
		for _, a := range client.Actions() {
			calls = append(calls, a.GetVerb()+" "+a.GetResource().GroupVersion().String()+"/"+a.GetResource().Resource)
		}
		if !slices.Equal(calls, []string{"list v1/nodes", "list v1/pods", "list events.k8s.io/v1/events"}) {
			t.Fatal(calls)
		}
	})
}

func TestReportRejectsForeignWork(t *testing.T) {
	client := clusterFixture()
	e := executor(t, client, fixtureDiscovery(t, launch, description))
	for _, change := range []func(*Owner){
		func(o *Owner) { o.TaskUID = "replacement" },
		func(o *Owner) { o.ActorUID = "replacement" },
		func(o *Owner) { o.Task = "other" },
		func(o *Owner) { o.Atespace = "other" },
	} {
		r := dueRequest()
		change(&r.Owner)
		if ref, err := e.Execute(t.Context(), r); ref != "" || !errors.Is(err, ErrOwner) || !errors.Is(err, ErrPermanent) {
			t.Fatal(ref, err)
		}
	}
	if len(client.Actions()) != 0 || len(e.reports) != 0 {
		t.Fatal("foreign work reached Kubernetes or cache")
	}
}

func TestReportDiscoveryUnavailable(t *testing.T) {
	client := clusterFixture()
	offline := errors.New("AX temporarily unavailable")
	if _, err := NewReportExecutor(t.Context(), client, func(context.Context) (Owner, error) {
		return Owner{}, nil
	}); !errors.Is(err, ErrOwner) {
		t.Fatal("accepted incomplete identity")
	}
	discover := func(context.Context) (Owner, error) { return Owner{}, offline }
	if _, err := NewReportExecutor(t.Context(), client, discover); !errors.Is(err, offline) {
		t.Fatal(err)
	}

	// A successful startup lookup is insufficient authorization for a later read.
	available := true
	e := executor(t, client, func(context.Context) (Owner, error) {
		if !available {
			return Owner{}, offline
		}
		return owner, nil
	})
	available = false
	if _, err := e.Execute(t.Context(), dueRequest()); !errors.Is(err, offline) || errors.Is(err, ErrPermanent) {
		t.Fatalf("lookup outage must remain retryable: %v", err)
	}
	if len(client.Actions()) != 0 || len(e.reports) != 0 {
		t.Fatal("ran under stale identity")
	}
}

func TestReportReplacement(t *testing.T) {
	for _, when := range []string{"before reads", "during reads", "after publication"} {
		t.Run(when, func(t *testing.T) {
			client := clusterFixture()
			current := owner
			e := executor(t, client, func(context.Context) (Owner, error) { return current, nil })
			switch when {
			case "before reads":
				current.ActorUID = "actor-2"
			case "during reads":
				client.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
					current.ActorUID = "actor-2"
					return false, nil, nil
				})
			}
			ref, err := e.Execute(t.Context(), dueRequest())
			if when == "after publication" {
				if err != nil {
					t.Fatal(err)
				}
				current.ActorUID = "actor-2"
				if _, err := e.Report(t.Context(), ref); !errors.Is(err, ErrOwner) {
					t.Fatal(err)
				}
				return
			}
			if ref != "" || !errors.Is(err, ErrOwner) || len(e.reports) != 0 {
				t.Fatal("published despite changed owner")
			}
			if when == "before reads" && len(client.Actions()) != 0 {
				t.Fatal("read cluster after replacement")
			}
		})
	}
}

func TestReportErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		permanent bool
	}{
		{"forbidden", apierrors.NewForbidden(corev1.Resource("pods"), "", errors.New("private-fixture")), true},
		{"temporary", errors.New("private-fixture"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clusterFixture()
			client.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, tc.err })
			e := executor(t, client, fixtureDiscovery(t, launch, description))
			ref, err := e.Execute(t.Context(), dueRequest())
			if ref != "" || err == nil || errors.Is(err, ErrPermanent) != tc.permanent || strings.Contains(err.Error(), "private-fixture") || len(e.reports) != 0 || len(client.Actions()) != 2 {
				t.Fatal("incorrect failure handling")
			}
		})
	}
}

func TestReportFollowsPages(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("list", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		opts := a.(ktesting.ListActionImpl).GetListOptions()
		if opts.Limit == 0 {
			t.Fatal("unbounded list")
		}
		page := &corev1.PodList{}
		switch opts.Continue {
		case "":
			page.Items = []corev1.Pod{*testPod("z", corev1.PodPending, false)}
			page.Continue = "next"
		case "next":
			page.Items = []corev1.Pod{*testPod("a", corev1.PodPending, false)}
		default:
			t.Fatal("unexpected page")
		}
		return true, page, nil
	})
	e := executor(t, client, fixtureDiscovery(t, launch, description))
	ref, err := e.Execute(t.Context(), dueRequest())
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Report(t.Context(), ref)
	if err != nil || out.Pods != 2 || !slices.Equal(out.UnreadyPods, []string{"app/a", "app/z"}) {
		t.Fatal(out, err)
	}
}

func TestReportSkipEarlyOrCancelled(t *testing.T) {
	client := clusterFixture()
	e := executor(t, client, fixtureDiscovery(t, launch, description))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := dueRequest()
	if _, err := e.Execute(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r.DueAt = r.DueAt.Add(time.Hour)
	if _, err := e.Execute(t.Context(), r); err == nil {
		t.Fatal("executed early")
	}
	if len(client.Actions()) != 0 {
		t.Fatal("unexpected reads")
	}
}
