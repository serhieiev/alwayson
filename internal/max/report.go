package max

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ClusterReport is an observation over a time interval. WarningObjects counts
// retained Event objects, not individual occurrences or open incidents.
type ClusterReport struct {
	Request
	StartedAt         time.Time `json:"startedAt"`
	CompletedAt       time.Time `json:"completedAt"`
	Nodes             int       `json:"nodes"`
	ReadyNodes        int       `json:"readyNodes"`
	UnreadyNodes      []string  `json:"unreadyNodes,omitempty"`
	Pods              int       `json:"pods"`
	ReadyPods         int       `json:"readyPods"`
	SucceededPods     int       `json:"succeededPods"`
	FailedPods        int       `json:"failedPods"`
	PendingPods       int       `json:"pendingPods"`
	TerminatingPods   int       `json:"terminatingPods"`
	UnreadyPods       []string  `json:"unreadyPods,omitempty"`
	ContainerRestarts int64     `json:"containerRestarts"`
	WarningObjects    int       `json:"warningObjects"`
}

// ReportExecutor is bound at startup to one verified identity. Its in-memory
// result cache provides process-local idempotency, not durable publication.
type ReportExecutor struct {
	client   kubernetes.Interface
	discover func(context.Context) (Owner, error)
	owner    Owner
	mu       sync.Mutex
	reports  map[string]ClusterReport
}

func NewReportExecutor(ctx context.Context, client kubernetes.Interface, discover func(context.Context) (Owner, error)) (*ReportExecutor, error) {
	if client == nil || discover == nil {
		return nil, errors.New("max: Kubernetes client and identity discovery required")
	}
	o, err := discover(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(o.Task) == "" || strings.TrimSpace(o.Atespace) == "" || strings.TrimSpace(o.TaskUID) == "" || strings.TrimSpace(o.ActorUID) == "" {
		return nil, ErrOwner
	}
	return &ReportExecutor{client: client, discover: discover, owner: o, reports: make(map[string]ClusterReport)}, nil
}

func (e *ReportExecutor) Owner() Owner { return e.owner }

// ValidateOwner rechecks the live actor before accessing this owner's work.
func (e *ReportExecutor) ValidateOwner(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	live, err := e.discover(ctx)
	if errors.Is(err, ErrOwner) || (err == nil && live != e.owner) {
		return errors.Join(ErrPermanent, ErrOwner)
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

// Execute implements the controller's Execute callback. Only metadata and
// status counts leave the collector. No Pod specs, logs or Event text.
func (e *ReportExecutor) Execute(ctx context.Context, r Request) (string, error) {
	if r.Owner != e.owner {
		return "", errors.Join(ErrPermanent, ErrOwner)
	}
	if strings.TrimSpace(r.ID) == "" || r.RequestedAt.IsZero() || !r.DueAt.After(r.RequestedAt) {
		return "", ErrPermanent
	}
	if time.Now().Before(r.DueAt) {
		return "", errors.New("max: report not due")
	}
	if err := e.ValidateOwner(ctx); err != nil {
		return "", err
	}

	key, _ := json.Marshal(struct {
		Owner Owner
		ID    string
	}{r.Owner, r.ID})
	ref := fmt.Sprintf("memory://max/%x", sha256.Sum256(key))
	e.mu.Lock()
	prev, ok := e.reports[ref]
	e.mu.Unlock()
	if ok {
		if !sameRequest(prev.Request, r) {
			return "", errors.Join(ErrPermanent, ErrIDReuse)
		}
		return ref, nil
	}

	report := ClusterReport{Request: r, StartedAt: time.Now().UTC()}
	if err := report.collect(ctx, e.client); err != nil {
		return "", err
	}
	if err := e.ValidateOwner(ctx); err != nil {
		return "", err
	}
	report.CompletedAt = time.Now().UTC()

	e.mu.Lock()
	defer e.mu.Unlock()
	if prev, ok := e.reports[ref]; ok {
		if !sameRequest(prev.Request, r) {
			return "", errors.Join(ErrPermanent, ErrIDReuse)
		}
	} else {
		e.reports[ref] = report
	}
	return ref, nil
}

func sameRequest(a, b Request) bool {
	return a.Owner == b.Owner && a.ID == b.ID && a.RequestedAt.Equal(b.RequestedAt) && a.DueAt.Equal(b.DueAt)
}

// Report returns an independent snapshot only to the same running owner.
func (e *ReportExecutor) Report(ctx context.Context, ref string) (ClusterReport, error) {
	if err := e.ValidateOwner(ctx); err != nil {
		return ClusterReport{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.reports[ref]
	if !ok {
		return ClusterReport{}, ErrNotFound
	}
	r.UnreadyNodes = slices.Clone(r.UnreadyNodes)
	r.UnreadyPods = slices.Clone(r.UnreadyPods)
	return r, nil
}

func (r *ClusterReport) collect(ctx context.Context, client kubernetes.Interface) error {
	nodes := client.CoreV1().Nodes()
	if err := pages(ctx, "nodes", func(opts metav1.ListOptions) (string, error) {
		list, err := nodes.List(ctx, opts)
		if err != nil {
			return "", err
		}
		for i := range list.Items {
			node := &list.Items[i]
			r.Nodes++
			if slices.ContainsFunc(node.Status.Conditions, func(c corev1.NodeCondition) bool {
				return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
			}) {
				r.ReadyNodes++
			} else {
				r.UnreadyNodes = append(r.UnreadyNodes, node.Name)
			}
		}
		return list.Continue, nil
	}); err != nil {
		return err
	}

	pods := client.CoreV1().Pods(metav1.NamespaceAll)
	if err := pages(ctx, "pods", func(opts metav1.ListOptions) (string, error) {
		list, err := pods.List(ctx, opts)
		if err != nil {
			return "", err
		}
		for i := range list.Items {
			r.observePod(&list.Items[i])
		}
		return list.Continue, nil
	}); err != nil {
		return err
	}

	events := client.EventsV1().Events(metav1.NamespaceAll)
	if err := pages(ctx, "events", func(opts metav1.ListOptions) (string, error) {
		opts.FieldSelector = "type=Warning"
		list, err := events.List(ctx, opts)
		if err != nil {
			return "", err
		}
		for i := range list.Items {
			if list.Items[i].Type == corev1.EventTypeWarning {
				r.WarningObjects++
			}
		}
		return list.Continue, nil
	}); err != nil {
		return err
	}
	slices.Sort(r.UnreadyNodes)
	slices.Sort(r.UnreadyPods)
	return nil
}

func (r *ClusterReport) observePod(p *corev1.Pod) {
	r.Pods++
	for _, statuses := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses, p.Status.EphemeralContainerStatuses} {
		for _, c := range statuses {
			r.ContainerRestarts += int64(c.RestartCount)
		}
	}
	if p.DeletionTimestamp != nil {
		r.TerminatingPods++
		return
	}
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		r.SucceededPods++
		return
	case corev1.PodFailed:
		r.FailedPods++
	case corev1.PodPending:
		r.PendingPods++
	case corev1.PodRunning:
		if slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		}) {
			r.ReadyPods++
			return
		}
	}
	r.UnreadyPods = append(r.UnreadyPods, p.Namespace+"/"+p.Name)
}

func pages(ctx context.Context, resource string, read func(metav1.ListOptions) (string, error)) error {
	opts := metav1.ListOptions{Limit: 500}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := read(opts)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
				return fmt.Errorf("%w: access denied listing %s", ErrPermanent, resource)
			}
			return fmt.Errorf("max: unable to list %s", resource)
		}
		if next == "" {
			return nil
		}
		if next == opts.Continue {
			return fmt.Errorf("max: repeated continuation token listing %s", resource)
		}
		opts.Continue = next
	}
}
