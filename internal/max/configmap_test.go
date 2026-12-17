package max

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/retry"
)

const namespace = "alwayson"
const configName = "max-alwayson-work"

var configMaps = corev1.SchemeGroupVersion.WithResource("configmaps")

func newClient() *fake.Clientset {
	return fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: configName, ResourceVersion: "rv-A"},
	})
}

func newStore(t *testing.T, client *fake.Clientset) *ConfigMapStore {
	t.Helper()
	s, err := NewConfigMapStore(client.CoreV1().ConfigMaps(namespace), configName)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func snapshot(t *testing.T, client *fake.Clientset) *corev1.ConfigMap {
	t.Helper()
	obj, err := client.Tracker().Get(configMaps, namespace, configName)
	if err != nil {
		t.Fatal(err)
	}
	return obj.(*corev1.ConfigMap)
}

func replace(t *testing.T, client *fake.Clientset, cm *corev1.ConfigMap) {
	t.Helper()
	if err := client.Tracker().Update(configMaps, cm, namespace); err != nil {
		t.Fatal(err)
	}
}

func TestConfigMapRestoreAndDeduplicate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := newClient()
		first := controller(t, newStore(t, client), unexpected)
		w := schedule(t, first)
		if w.Version != 1 {
			t.Fatal(w)
		}
		advance(2 * time.Minute)
		// A new controller and store have no in-memory state from submission.
		second := controller(t, newStore(t, client), func(_ context.Context, r Request) (string, error) {
			if r != w.Request {
				t.Errorf("restored a different request: %+v", r)
			}
			return "test/result", nil
		})
		defer start(t, second)()
		if got := schedule(t, second); got != w {
			t.Fatalf("resubmitted: %+v", got)
		}
		advance(3*time.Minute - time.Nanosecond)
		check(t, second, Pending, 0)
		advance(time.Nanosecond)
		got := check(t, first, Succeeded, 1)
		if got.ReportRef != "test/result" || got.Version != 3 || !got.StartedAt.Equal(w.DueAt) {
			t.Fatalf("completion: %+v", got)
		}
		// Replay including terminal records must never dispatch a second time.
		defer start(t, controller(t, newStore(t, client), unexpected))()
		advance(time.Minute)
		for _, a := range client.Actions() {
			if a.GetResource() != configMaps || a.GetNamespace() != namespace {
				t.Fatalf("unexpected scope: %v", a)
			}
			switch act := a.(type) {
			case ktesting.GetAction:
				if act.GetName() != configName {
					t.Fatal(act.GetName())
				}
			case ktesting.UpdateAction:
				if act.GetObject().(*corev1.ConfigMap).Name != configName {
					t.Fatal("wrong update target")
				}
			default:
				t.Fatalf("unexpected API verb: %s", a.GetVerb())
			}
		}
	})
}

func TestConfigMapRestoresRetryDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := newClient()
		first := controller(t, newStore(t, client), func(context.Context, Request) (string, error) {
			return "", errors.New("temporary failure")
		})
		stop := start(t, first)
		initial := schedule(t, first)
		advance(5 * time.Minute)
		stop()
		retryWork := check(t, first, RetryPending, 1)
		if !retryWork.RetryAt.Equal(initial.DueAt.Add(time.Second)) {
			t.Fatalf("unexpected retry time %s", retryWork.RetryAt)
		}
		second := controller(t, newStore(t, client), func(context.Context, Request) (string, error) {
			return "test/recovered", nil
		})
		defer start(t, second)()
		advance(time.Second - time.Nanosecond)
		check(t, second, RetryPending, 1)
		advance(time.Nanosecond)
		result := check(t, first, Succeeded, 2)
		if result.LastAttemptAt != retryWork.RetryAt || result.StartedAt != initial.DueAt ||
			!result.RetryAt.IsZero() || result.Version != 5 {
			t.Fatalf("lost retry state: %+v", result)
		}
	})
}

// client-go's simple tracker does not enforce resourceVersion for us.
// Commit an intervening writer's edit and return a real Kubernetes 409.
// A retry must fetch rv-B and retain the other writer's data.
func conflictOnce(t *testing.T, client *fake.Clientset, edit func(*corev1.ConfigMap)) *int {
	t.Helper()
	calls := 0
	client.PrependReactor("update", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		calls++
		submitted := a.(ktesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		live := snapshot(t, client)
		if submitted.ResourceVersion != live.ResourceVersion {
			t.Fatalf("stale resourceVersion %q vs %q", submitted.ResourceVersion, live.ResourceVersion)
		}
		if calls > 1 {
			return false, nil, nil
		}
		edit(live)
		live.ResourceVersion = "rv-B"
		replace(t, client, live)
		return true, nil, apierrors.NewConflict(configMaps.GroupResource(), configName, errors.New("concurrent write"))
	})
	return &calls
}

func TestConfigMapConflictPreservesOtherWork(t *testing.T) {
	client := newClient()
	s := newStore(t, client)
	c := controller(t, s, unexpected)
	first := schedule(t, c)
	other := first
	other.ID = "work/other: №2"
	raw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	updates := conflictOnce(t, client, func(cm *corev1.ConfigMap) {
		cm.Data[workKey(other.ID)] = string(raw)
		cm.Data["unrelated"] = "preserve"
		cm.BinaryData = map[string][]byte{"bytes": []byte("untouched")}
		cm.Labels = map[string]string{"app": "max"}
	})
	got, err := c.Cancel(t.Context(), first.ID)
	if err != nil || got.Version != 2 || *updates != 2 {
		t.Fatalf("updates=%d saved=%+v err=%v", *updates, got, err)
	}
	cm := snapshot(t, client)
	if cm.Data["unrelated"] != "preserve" || string(cm.BinaryData["bytes"]) != "untouched" || cm.Labels["app"] != "max" {
		t.Fatal("lost unrelated configuration")
	}
	if items, err := s.List(t.Context()); err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	if saved, err := s.Load(t.Context(), other.ID); err != nil || saved != other {
		t.Fatal(saved, err)
	}
	check(t, c, Cancelled, 0)
}

func TestConfigMapConflictRejectsStaleClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := newClient()
		s := newStore(t, client)
		c := controller(t, s, unexpected)
		w := schedule(t, c)
		advance(5 * time.Minute)
		updates := conflictOnce(t, client, func(cm *corev1.ConfigMap) {
			cancelled := w
			cancelled.Version++
			cancelled.Phase = Cancelled
			cancelled.CompletedAt = time.Now().UTC()
			data, err := json.Marshal(cancelled)
			if err != nil {
				t.Fatal(err)
			}
			cm.Data[workKey(w.ID)] = string(data)
		})
		if _, err := c.reconcile(t.Context(), w.ID); !errors.Is(err, ErrConflict) || *updates != 1 {
			t.Fatalf("stale claim: updates=%d err=%v", *updates, err)
		}
		if _, err := c.reconcile(t.Context(), w.ID); err != nil {
			t.Fatal(err)
		}
		check(t, c, Cancelled, 0)
	})
}

func TestConfigMapImmutableRequest(t *testing.T) {
	client := newClient()
	s := newStore(t, client)
	w := schedule(t, controller(t, s, unexpected))
	client.ClearActions()
	for _, change := range []func(*Work){
		func(x *Work) { x.Owner.ActorUID = "replacement" },
		func(x *Work) { x.RequestedAt = x.RequestedAt.Add(time.Second) },
		func(x *Work) { x.DueAt = x.DueAt.Add(time.Second) },
		func(x *Work) { x.Version = 0 },
		func(x *Work) { x.Version++ },
		func(x *Work) { x.ID = "absent" },
	} {
		copy := w
		change(&copy)
		if _, err := s.Save(t.Context(), copy); !errors.Is(err, ErrConflict) {
			t.Errorf("expected conflict, got %v", err)
		}
	}
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" {
			t.Fatal(a.GetVerb())
		}
	}
}

func TestConfigMapAPIErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			err      error
			attempts int
		}{
			{apierrors.NewConflict(configMaps.GroupResource(), configName, errors.New("busy")), retry.DefaultRetry.Steps},
			{apierrors.NewForbidden(configMaps.GroupResource(), configName, errors.New("denied")), 1},
		} {
			client := newClient()
			s := newStore(t, client)
			c := controller(t, s, unexpected)
			updates := 0
			client.PrependReactor("update", "configmaps", func(ktesting.Action) (bool, runtime.Object, error) {
				updates++
				return true, nil, tc.err
			})
			if _, err := c.Schedule(t.Context(), "x", time.Minute); !errors.Is(err, tc.err) || updates != tc.attempts {
				t.Fatalf("unexpected error %v after %d attempts", err, updates)
			}
			if _, err := s.Load(t.Context(), "x"); !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
		}
	})
}

func TestConfigMapUnavailable(t *testing.T) {
	client := fake.NewSimpleClientset()
	s := newStore(t, client)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Load(t.Context(), "x"); !apierrors.IsNotFound(err) || errors.Is(err, ErrNotFound) {
		t.Fatalf("absent ConfigMap must be distinguishable from missing work: %v", err)
	}
	if _, err := controller(t, s, unexpected).Schedule(t.Context(), "x", time.Minute); !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" {
			t.Fatal("must not create a ConfigMap")
		}
	}
}

func TestConfigMapRequiresVersion(t *testing.T) {
	client := newClient()
	cm := snapshot(t, client)
	cm.ResourceVersion = ""
	replace(t, client, cm)
	c := controller(t, newStore(t, client), unexpected)
	if _, err := c.Schedule(t.Context(), "x", time.Minute); err == nil {
		t.Fatal("submitted an unconditional update")
	}
	if actions := client.Actions(); len(actions) != 1 || actions[0].GetVerb() != "get" {
		t.Fatalf("expected only a get, got %d calls", len(actions))
	}
}

func TestConfigMapMalformedRecord(t *testing.T) {
	client := newClient()
	s := newStore(t, client)
	w := schedule(t, controller(t, s, unexpected))
	missingLease := w
	missingLease.Phase = Running
	missingLease.Attempts = 1
	bad, err := json.Marshal(missingLease)
	if err != nil {
		t.Fatal(err)
	}
	cm := snapshot(t, client)
	for _, value := range []string{"{", "{}", string(bad)} {
		cm.Data[workKey(w.ID)] = value
		replace(t, client, cm)
		if _, err := s.List(t.Context()); err == nil {
			t.Fatal("listed corrupt record")
		}
		if _, err := s.Load(t.Context(), w.ID); err == nil {
			t.Fatal("read corrupt record")
		}
		if _, err := s.Save(t.Context(), w); err == nil {
			t.Fatal("overwrote corrupt record")
		}
	}
}
