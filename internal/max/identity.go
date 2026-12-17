package max

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/yaml"
	typedcore "k8s.io/client-go/kubernetes/typed/core/v1"
)

// AXIdentity joins the guest's immutable launch metadata with live actor
// status. Server must come from operator configuration, never a tool call.
// No fallback to a host kube context, session ID or user-supplied actor UID.
type AXIdentity struct {
	Server string
	// Alternative for guests without AX API access. The operator binds the
	// two AX-issued UIDs before resume. The guest has read-only access.
	Bindings    typedcore.ConfigMapInterface
	BindingName string
}

const metadataPath = "/metadata/v1alpha1/ax/task"

var metadataTransport = &http.Transport{DisableKeepAlives: true} // no environment proxy

func (a AXIdentity) Discover(ctx context.Context) (Owner, error) {
	return a.discover(ctx, os.Getenv("AX_METADATA_URL"), metadataTransport, func(ctx context.Context, args ...string) ([]byte, error) {
		// Course image and CLI format pinned to AX v0.4.0-rc.2.
		cmd := exec.CommandContext(ctx, "/usr/local/bin/ax", args...)
		cmd.Env = []string{"HOME=/tmp"}
		return cmd.Output()
	})
}

type axCommand func(context.Context, ...string) ([]byte, error)

func (a AXIdentity) discover(ctx context.Context, base string, transport http.RoundTripper, run axCommand) (Owner, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if a.Bindings != nil || a.BindingName != "" {
		if a.Bindings == nil || a.BindingName == "" || a.Server != "" {
			return Owner{}, ErrOwner
		}
	} else {
		server, err := url.Parse(a.Server)
		if err != nil || (server.Scheme != "http" && server.Scheme != "https") || server.Hostname() == "" ||
			server.User != nil || server.RawQuery != "" || server.Fragment != "" || (server.Path != "" && server.Path != "/") {
			return Owner{}, errors.New("max: explicit AX server URL required")
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return Owner{}, errors.New("max: invalid AX metadata URL")
	}
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return Owner{}, errors.New("max: AX metadata must be on loopback")
	}
	u.Path = metadataPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Owner{}, errors.New("max: invalid AX metadata request")
	}
	// RoundTrip never follows redirects. The response and CLI output can
	// contain credentials, so keep both out of logs and returned errors.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return Owner{}, discoveryError(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Owner{}, discoveryError(ctx)
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return Owner{}, discoveryError(ctx)
	}
	var task struct {
		APIVersion string
		Kind       string
		Metadata   struct{ Name, Atespace, UID string }
	}
	if yaml.Unmarshal(data, &task) != nil || task.APIVersion != "ax.io/v1alpha1" || task.Kind != "Task" {
		return Owner{}, ErrOwner
	}
	m := task.Metadata
	if len(validation.IsDNS1123Subdomain(m.Name)) != 0 || len(validation.IsDNS1123Subdomain(m.Atespace)) != 0 || !validUID(m.UID) {
		return Owner{}, ErrOwner
	}
	if a.Bindings != nil {
		binding, err := a.Bindings.Get(ctx, a.BindingName, metav1.GetOptions{})
		if err != nil {
			return Owner{}, discoveryError(ctx)
		}
		data := binding.Data
		if data["task"] != m.Name || data["atespace"] != m.Atespace || data["taskUID"] != m.UID ||
			data["actor"] != m.Name || !validUID(data["actorUID"]) || binding.DeletionTimestamp != nil {
			return Owner{}, ErrOwner
		}
		return Owner{Task: m.Name, Atespace: m.Atespace, TaskUID: m.UID, ActorUID: data["actorUID"]}, nil
	}
	output, err := run(ctx, "--server", a.Server, "-a", m.Atespace, "describe", "task", m.Name)
	if err != nil {
		return Owner{}, discoveryError(ctx)
	}

	// Read only the fixed header emitted by describeTask. Never search the
	// free-form command or environment for identity fields.
	var live Owner
	var state, actor string
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"Name", &live.Task}, {"Atespace", &live.Atespace}, {"UID", &live.TaskUID},
		{"State", &state}, {"Actor", &actor}, {"Actor UID", &live.ActorUID},
	} {
		var line []byte
		line, output, _ = bytes.Cut(output, []byte("\n"))
		value, ok := bytes.CutPrefix(line, []byte(field.key+":"))
		if !ok {
			return Owner{}, ErrOwner
		}
		*field.dst = string(bytes.TrimSpace(value))
	}
	if live.Task != m.Name || live.Atespace != m.Atespace || live.TaskUID != m.UID ||
		state != "Running" || actor != m.Name || !validUID(live.ActorUID) {
		return Owner{}, ErrOwner
	}
	return live, nil
}

func validUID(id string) bool {
	return len(validation.IsDNS1123Label(id)) == 0
}

func discoveryError(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("max: AX identity lookup unavailable")
}
