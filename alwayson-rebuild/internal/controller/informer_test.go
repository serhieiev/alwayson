package controller

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCancelWhileWaitingForInitialSync(t *testing.T) {
	started := make(chan struct{})
	var first sync.Once
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host: "https://kind.invalid",
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if got, want := req.URL.Path, "/apis/events.k8s.io/v1/namespaces/alwayson-lab/events"; got != want {
				t.Errorf("requested %q, want %q", got, want)
			}
			first.Do(func() { close(started) })
			<-req.Context().Done()
			return nil, req.Context().Err()
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- NewWatch(client, "alwayson-lab", 0).Run(ctx, LogOptions{}, zerolog.Nop(), nil) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("informer never requested Events")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v, want cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("informer still running after cancellation during startup")
	}
}
