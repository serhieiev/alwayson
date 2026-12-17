package max

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"k8s.io/client-go/util/workqueue"
)

const (
	maxAttempts    = 3
	attemptTimeout = time.Minute
)

var (
	ErrPermanent      = errors.New("max: permanent executor failure")
	ErrIDReuse        = errors.New("max: request ID already used with a different delay")
	ErrNotCancellable = errors.New("max: work already running or finished")
)

// Execute must honor cancellation and return a stable, non-secret report reference.
// Use the owner and request ID as the idempotency key. A process can crash
// after publishing a report but before saving its reference.
type Execute func(context.Context, Request) (string, error)

type Controller struct {
	owner   Owner
	store   Store
	execute Execute

	mu    sync.Mutex
	queue workqueue.TypedRateLimitingInterface[string]
}

func New(owner Owner, store Store, execute Execute) (*Controller, error) {
	if strings.TrimSpace(owner.Atespace) == "" || strings.TrimSpace(owner.Task) == "" ||
		strings.TrimSpace(owner.TaskUID) == "" || strings.TrimSpace(owner.ActorUID) == "" {
		return nil, errors.New("max: incomplete owner")
	}
	if store == nil || execute == nil {
		return nil, errors.New("max: store and report executor required")
	}
	return &Controller{owner: owner, store: store, execute: execute}, nil
}

// Schedule records the original deadline even if the caller retries later.
// Requests accepted before Run are picked up by its initial scan.
func (c *Controller) Schedule(ctx context.Context, id string, delay time.Duration) (Work, error) {
	if strings.TrimSpace(id) == "" || delay <= 0 {
		return Work{}, errors.New("max: request ID and positive delay required")
	}
	now := time.Now().UTC()
	w, err := c.store.Save(ctx, Work{
		Request: Request{ID: id, Owner: c.owner, RequestedAt: now, DueAt: now.Add(delay)},
		Phase:   Pending,
	})
	if errors.Is(err, ErrConflict) {
		w, err = c.Get(ctx, id)
		if err == nil && w.DueAt.Sub(w.RequestedAt) != delay {
			return Work{}, ErrIDReuse
		}
	}
	if err != nil {
		return Work{}, err
	}
	c.mu.Lock()
	if c.queue != nil {
		c.queue.Add(id)
	}
	c.mu.Unlock()
	return w, nil
}

func (c *Controller) Get(ctx context.Context, id string) (Work, error) {
	w, err := c.store.Load(ctx, id)
	if err != nil {
		return Work{}, err
	}
	if w.Owner != c.owner {
		return Work{}, ErrOwner
	}
	return w, nil
}

// Cancel races safely with claiming work. A conflicting save requires a fresh read.
func (c *Controller) Cancel(ctx context.Context, id string) (Work, error) {
	w, err := c.Get(ctx, id)
	if err != nil {
		return Work{}, err
	}
	switch w.Phase {
	case Cancelled:
		return w, nil
	case Pending, RetryPending:
		w.Phase, w.CompletedAt = Cancelled, time.Now().UTC()
		w.RetryAt, w.Reason = time.Time{}, ""
		return c.store.Save(ctx, w)
	default:
		return Work{}, ErrNotCancellable
	}
}

// Run reconciles one key at a time until cancellation. Register the queue
// before listing so a concurrent Schedule cannot miss startup.
func (c *Controller) Run(ctx context.Context) error {
	c.mu.Lock()
	if c.queue != nil {
		c.mu.Unlock()
		return errors.New("max: controller already running")
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.NewTypedItemExponentialFailureRateLimiter[string](time.Second, time.Minute))
	c.queue = q
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.queue = nil
		c.mu.Unlock()
		q.ShutDown()
	}()
	items, err := c.store.List(ctx)
	if err != nil {
		return err
	}
	for _, w := range items {
		if w.Owner == c.owner && (w.Phase == Pending || w.Phase == RetryPending || w.Phase == Running) {
			q.Add(w.ID)
		}
	}
	stop := context.AfterFunc(ctx, q.ShutDown)
	defer stop()
	for ctx.Err() == nil {
		id, shutdown := q.Get()
		if shutdown {
			break
		}
		next, err := c.reconcile(ctx, id)
		if err != nil && ctx.Err() == nil {
			zerolog.Ctx(ctx).Warn().Str("work_id", id).Int("requeues", q.NumRequeues(id)).Msg("MAX store operation failed, retrying")
			q.AddRateLimited(id)
		} else {
			q.Forget(id)
			if !next.IsZero() {
				q.AddAfter(id, time.Until(next))
			}
		}
		q.Done(id)
	}
	return nil
}

// reconcile returns the next absolute wake-up time. Store errors use queue
// backoff. Report retries have their own persisted budget and deadline.
func (c *Controller) reconcile(ctx context.Context, id string) (time.Time, error) {
	w, err := c.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrOwner) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now().UTC()
	next := w.DueAt
	switch w.Phase {
	case Pending:
	case RetryPending:
		if w.RetryAt.After(next) {
			next = w.RetryAt
		}
	case Running:
		next = w.LeaseUntil
	default:
		return time.Time{}, nil
	}
	if now.Before(next) {
		return next, nil
	}
	if w.Attempts >= maxAttempts {
		// The last worker may have published before losing its completion write.
		w.Phase, w.Reason, w.CompletedAt = Failed, "OutcomeUnknown", now
		w.LeaseUntil = time.Time{}
		_, err = c.store.Save(ctx, w)
		return time.Time{}, err
	}

	w.Phase, w.Reason, w.RetryAt = Running, "", time.Time{}
	w.Attempts++
	if w.StartedAt.IsZero() {
		w.StartedAt = now
	}
	w.LastAttemptAt, w.LeaseUntil = now, now.Add(attemptTimeout)
	w, err = c.store.Save(ctx, w)
	if err != nil {
		return time.Time{}, err
	}

	// A slow store can consume the whole lease. Never start a stale attempt.
	if ctx.Err() != nil || !time.Now().Before(w.LeaseUntil) {
		return w.LeaseUntil, ctx.Err()
	}
	runCtx, cancel := context.WithDeadline(ctx, w.LeaseUntil)
	ref, runErr := c.execute(runCtx, w.Request)
	cancel()
	if ctx.Err() != nil {
		// Leave the claim intact. Recovery waits for the lease to expire.
		return time.Time{}, ctx.Err()
	}
	done := time.Now().UTC()
	w.LeaseUntil = time.Time{}
	switch {
	case runErr == nil && strings.TrimSpace(ref) != "":
		w.Phase, w.CompletedAt, w.ReportRef = Succeeded, done, ref
	case errors.Is(runErr, ErrPermanent):
		w.Phase, w.CompletedAt, w.Reason = Failed, done, "PermanentFailure"
	case runErr == nil:
		w.Phase, w.CompletedAt, w.Reason = Failed, done, "MissingReportRef"
	case w.Attempts >= maxAttempts:
		w.Phase, w.CompletedAt, w.Reason = Failed, done, "AttemptsExhausted"
	default:
		w.Phase, w.Reason = RetryPending, "TransientFailure"
		w.RetryAt = done.Add(time.Second << (w.Attempts - 1))
	}
	_, err = c.store.Save(ctx, w)
	return w.RetryAt, err
}
