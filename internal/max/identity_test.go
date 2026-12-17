package max

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const testServer = "http://ax-server.ax-system.svc.cluster.local:8080"
const testBase = "http://127.0.0.1:9881"
const launch = `apiVersion: ax.io/v1alpha1
kind: Task
metadata:
  atespace: default
  name: alwayson
  uid: task-1
spec:
  sessionId: not-the-actor
  env: [{name: EXAMPLE, value: private-fixture}]
`
const description = `Name:         alwayson
Atespace:     default
UID:          task-1
State:        Running
Actor:        alwayson
Actor UID:    actor-1
Session ID:   not-the-actor
Environment:  private-fixture
Actor UID:    forged
`

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureDiscovery(t *testing.T, body, header string) func(context.Context) (Owner, error) {
	t.Helper()
	return func(ctx context.Context) (Owner, error) {
		return (AXIdentity{Server: testServer}).discover(ctx, testBase, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.String() != testBase+"/metadata/v1alpha1/ax/task" {
				t.Errorf("unexpected metadata request")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}), func(_ context.Context, args ...string) ([]byte, error) {
			if !slices.Equal(args, []string{"--server", testServer, "-a", "default", "describe", "task", "alwayson"}) {
				t.Errorf("unexpected command or target")
			}
			return []byte(header), nil
		})
	}
}

func TestAXIdentity(t *testing.T) {
	got, err := fixtureDiscovery(t, launch, description)(t.Context())
	if err != nil || got != owner {
		t.Fatalf("owner=%+v err=%v", got, err)
	}
}

func TestAXRejectsInvalidIdentity(t *testing.T) {
	for _, tc := range []struct{ name, body, header string }{
		{"missing task UID", strings.Replace(launch, "uid: task-1", "", 1), description},
		{"malformed", "private-fixture: [", description},
		{"different task", launch, strings.Replace(description, "alwayson", "replacement", 1)},
		{"different atespace", launch, strings.Replace(description, "default", "other", 1)},
		{"different task UID", launch, strings.Replace(description, "task-1", "task-2", 1)},
		{"different actor", launch, strings.Replace(description, "Actor:        alwayson", "Actor:        other", 1)},
		{"missing actor UID", launch, strings.Replace(description, "actor-1", "<none>", 1)},
		{"suspended", launch, strings.Replace(description, "Running", "Suspended", 1)},
		{"injected header", launch, strings.Replace(description, "Actor UID:    actor-1\n", "", 1)},
		{"wrong kind", strings.Replace(launch, "kind: Task", "kind: Workspace", 1), description},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := fixtureDiscovery(t, tc.body, tc.header)(t.Context())
			if !errors.Is(err, ErrOwner) || got != (Owner{}) || strings.Contains(err.Error(), "private-fixture") {
				t.Fatal("invalid identity accepted or raw output exposed")
			}
		})
	}
}

func TestAXRequiresExplicitEndpoints(t *testing.T) {
	t.Setenv("AX_METADATA_URL", "")
	if _, err := (AXIdentity{Server: testServer}).Discover(t.Context()); err == nil {
		t.Fatal("missing guest endpoint must not fall back to another identity")
	}
	for _, base := range []string{"", "http://example.org:8080", "http://user:private-fixture@127.0.0.1:90", "http://localhost:80", "http://127.0.0.1:80/api", "http://127.0.0.1:80?x=1"} {
		_, err := (AXIdentity{Server: testServer}).discover(t.Context(), base, nil, nil)
		if err == nil || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal("unsafe endpoint")
		}
	}
	if _, err := (AXIdentity{}).discover(t.Context(), testBase, nil, nil); err == nil {
		t.Fatal("implicit server")
	}
}

func TestAXLookupFailuresAreRedacted(t *testing.T) {
	for _, status := range []int{200, 302, 503} {
		calls := 0
		_, err := (AXIdentity{Server: testServer}).discover(t.Context(), testBase, roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(launch))}, nil
		}), func(context.Context, ...string) ([]byte, error) {
			if status != 200 {
				t.Fatal("CLI after unsuccessful metadata GET")
			}
			return []byte(description), errors.New("private-fixture")
		})
		if err == nil || strings.Contains(err.Error(), "private-fixture") || calls != 1 {
			t.Fatal("lookup did not fail safely")
		}
	}
}
