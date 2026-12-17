package max

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var owner = Owner{Atespace: "default", Task: "alwayson", TaskUID: "task-1", ActorUID: "actor-1"}

func controller(t *testing.T, s Store, exec Execute) *Controller {
	t.Helper()
	c, err := New(owner, s, exec)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// All calls to start and advance run inside testing/synctest. The clock
// driving client-go's delays, executor deadlines and timestamps is virtual.
func start(t *testing.T, c *Controller) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	synctest.Wait()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func advance(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func schedule(t *testing.T, c *Controller) Work {
	t.Helper()
	w, err := c.Schedule(t.Context(), "report-1", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func check(t *testing.T, c *Controller, phase Phase, attempts int) Work {
	t.Helper()
	w, err := c.Get(t.Context(), "report-1")
	if err != nil || w.Phase != phase || w.Attempts != attempts {
		t.Fatalf("want %s with %d attempts, got %+v, err %v", phase, attempts, w, err)
	}
	return w
}

func TestFiveMinuteReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		c := controller(t, &MemoryStore{}, func(ctx context.Context, req Request) (string, error) {
			calls++
			if req.Owner != owner || req.ID != "report-1" || !time.Now().Equal(req.DueAt) {
				t.Errorf("unexpected execution at %v for %+v", time.Now(), req)
			}
			time.Sleep(2 * time.Second)
			return "test/report-1", nil
		})
		defer start(t, c)()
		w := schedule(t, c)
		if !w.RequestedAt.Equal(time.Now()) || !w.DueAt.Equal(time.Now().Add(5*time.Minute)) {
			t.Fatalf("wrong deadline: %+v", w)
		}
		advance(4*time.Minute + 59*time.Second)
		check(t, c, Pending, 0)
		if calls != 0 || schedule(t, c) != w {
			t.Fatal("early execution or duplicate changed the deadline")
		}
		if _, err := c.Schedule(t.Context(), w.ID, time.Minute); !errors.Is(err, ErrIDReuse) {
			t.Fatalf("changed delay: %v", err)
		}
		advance(time.Second)
		running := check(t, c, Running, 1)
		if !running.StartedAt.Equal(w.DueAt) || !running.LeaseUntil.After(w.DueAt) {
			t.Fatalf("claim: %+v", running)
		}
		if _, err := c.Cancel(t.Context(), w.ID); !errors.Is(err, ErrNotCancellable) {
			t.Fatalf("cancel running: %v", err)
		}
		advance(2 * time.Second)
		done := check(t, c, Succeeded, 1)
		if done.ReportRef != "test/report-1" || !done.CompletedAt.Equal(time.Now()) || !done.LeaseUntil.IsZero() {
			t.Fatalf("completion: %+v", done)
		}
		t.Logf("fake UTC request=%s due=%s started=%s finished=%s", w.RequestedAt, w.DueAt, done.StartedAt, done.CompletedAt)
		schedule(t, c)
		advance(10 * time.Minute)
		if calls != 1 || check(t, c, Succeeded, 1) != done {
			t.Fatal("completed request was repeated")
		}
	})
}

func TestCancelPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := controller(t, &MemoryStore{}, unexpected)
		defer start(t, c)()
		w := schedule(t, c)
		synctest.Wait()
		cancelled, err := c.Cancel(t.Context(), w.ID)
		if err != nil || cancelled.CompletedAt.IsZero() {
			t.Fatalf("cancel: %+v %v", cancelled, err)
		}
		if again, err := c.Cancel(t.Context(), w.ID); err != nil || again != cancelled {
			t.Fatalf("repeat cancel: %+v %v", again, err)
		}
		advance(6 * time.Minute)
		check(t, c, Cancelled, 0)
	})
}

func unexpected(context.Context, Request) (string, error) {
	panic("unexpected execution")
}

func TestOwnershipAndConflicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &MemoryStore{}
		c := controller(t, s, unexpected)
		w := schedule(t, c)
		for _, other := range []Owner{
			{owner.Atespace, owner.Task, owner.TaskUID, "replacement"},
			{owner.Atespace, owner.Task, "replacement", owner.ActorUID},
		} {
			replacement, err := New(other, s, unexpected)
			if err != nil {
				t.Fatal(err)
			}
			stop := start(t, replacement)
			advance(6 * time.Minute)
			if _, err := replacement.Get(t.Context(), w.ID); !errors.Is(err, ErrOwner) {
				t.Fatal(err)
			}
			if _, err := replacement.Cancel(t.Context(), w.ID); !errors.Is(err, ErrOwner) {
				t.Fatal(err)
			}
			if _, err := replacement.Schedule(t.Context(), w.ID, time.Minute); !errors.Is(err, ErrOwner) {
				t.Fatal(err)
			}
			stop()
		}
		if _, err := c.Cancel(t.Context(), w.ID); err != nil {
			t.Fatal(err)
		}
		w.Phase = Running
		if _, err := s.Save(t.Context(), w); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale claim: %v", err)
		}
		check(t, c, Cancelled, 0)
	})
}

func TestRetryBudgetSurvivesControllerRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &MemoryStore{}
		fail := func(context.Context, Request) (string, error) { return "", errors.New("temporary error") }
		c := controller(t, s, fail)
		stop := start(t, c)
		schedule(t, c)
		advance(5 * time.Minute)
		if w := check(t, c, RetryPending, 1); !w.RetryAt.Equal(time.Now().Add(time.Second)) {
			t.Fatal(w)
		}
		stop()
		c = controller(t, s, fail)
		defer start(t, c)()
		check(t, c, RetryPending, 1)
		advance(time.Second)
		if w := check(t, c, RetryPending, 2); !w.RetryAt.Equal(time.Now().Add(2 * time.Second)) {
			t.Fatal(w)
		}
		advance(time.Second)
		check(t, c, RetryPending, 2)
		advance(time.Second)
		if w := check(t, c, Failed, 3); w.Reason != "AttemptsExhausted" || !w.RetryAt.IsZero() {
			t.Fatal(w)
		}
		advance(time.Hour)
		check(t, c, Failed, 3)
	})
}

func TestOverdueWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &MemoryStore{}
		w := schedule(t, controller(t, s, unexpected))
		advance(7 * time.Minute)
		c := controller(t, s, func(context.Context, Request) (string, error) { return "", ErrPermanent })
		defer start(t, c)()
		out := check(t, c, Failed, 1)
		if out.StartedAt.Sub(w.DueAt) != 2*time.Minute || out.CompletedAt.IsZero() {
			t.Fatalf("lost deadline or start: %+v", out)
		}
		advance(time.Minute)
		check(t, c, Failed, 1)
	})
}

func TestShutdownDuringExecution(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &MemoryStore{}
		c := controller(t, s, func(ctx context.Context, _ Request) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		stop := start(t, c)
		schedule(t, c)
		advance(5 * time.Minute)
		stop()
		w := check(t, c, Running, 1)
		c = controller(t, s, func(context.Context, Request) (string, error) { return "recovered", nil })
		defer start(t, c)()
		advance(time.Until(w.LeaseUntil) - time.Nanosecond)
		check(t, c, Running, 1)
		advance(time.Nanosecond)
		if out := check(t, c, Succeeded, 2); out.StartedAt != w.StartedAt || out.LastAttemptAt != w.LeaseUntil {
			t.Fatal(out)
		}
	})
}

type loseCompletion struct {
	MemoryStore
	lost atomic.Bool
}

func (s *loseCompletion) Save(ctx context.Context, w Work) (Work, error) {
	if w.Phase == Succeeded && !s.lost.Swap(true) {
		return Work{}, errors.New("write failed after publication")
	}
	return s.MemoryStore.Save(ctx, w)
}

func TestLostCompletionUsesSameReportKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &loseCompletion{}
		reports := map[Request]string{}
		c := controller(t, s, func(_ context.Context, r Request) (string, error) {
			if _, ok := reports[r]; !ok {
				reports[r] = "saved-report"
			}
			return reports[r], nil
		})
		defer start(t, c)()
		schedule(t, c)
		advance(5 * time.Minute)
		check(t, c, Running, 1)
		advance(attemptTimeout)
		if w := check(t, c, Succeeded, 2); len(reports) != 1 || w.ReportRef != "saved-report" {
			t.Fatal(w)
		}
	})
}

func TestValidation(t *testing.T) {
	if _, err := New(Owner{}, &MemoryStore{}, unexpected); err == nil {
		t.Fatal("missing actor")
	}
	c := controller(t, &MemoryStore{}, unexpected)
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := c.Schedule(t.Context(), "x", d); err == nil {
			t.Fatal("invalid delay")
		}
	}
	if _, err := c.Schedule(t.Context(), " ", time.Minute); err == nil {
		t.Fatal("blank id")
	}
	if _, err := c.Get(t.Context(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// Hold both workers immediately before their first compare-and-swap. Both
// have observed Pending, but only one may start the report.
type racingStore struct {
	MemoryStore
	ready   chan struct{}
	release chan struct{}
}

func (s *racingStore) Save(ctx context.Context, w Work) (Work, error) {
	if w.Phase == Running && w.Attempts == 1 {
		s.ready <- struct{}{}
		<-s.release
	}
	return s.MemoryStore.Save(ctx, w)
}

func TestCompetingControllers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &racingStore{ready: make(chan struct{}, 2), release: make(chan struct{})}
		var calls atomic.Int32
		exec := func(ctx context.Context, r Request) (string, error) {
			calls.Add(1)
			time.Sleep(2 * time.Second)
			return "test/report-1", nil
		}
		first, second := controller(t, s, exec), controller(t, s, exec)
		schedule(t, first)
		defer start(t, first)()
		defer start(t, second)()
		advance(5 * time.Minute)
		bothReady := len(s.ready) == 2
		close(s.release)
		if !bothReady {
			t.Fatal("both controllers must attempt to claim the same version")
		}
		advance(time.Second)
		check(t, first, Running, 1)
		advance(2 * time.Minute)
		check(t, second, Succeeded, 1)
		if calls.Load() != 1 {
			t.Fatalf("report calls: %d", calls.Load())
		}
	})
}

func TestDeadlineAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		c := controller(t, &MemoryStore{}, func(ctx context.Context, r Request) (string, error) {
			calls++
			if calls == 1 {
				<-ctx.Done()
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Error(ctx.Err())
				}
				return "", ctx.Err()
			}
			return "test/retry", nil
		})
		defer start(t, c)()
		schedule(t, c)
		advance(5*time.Minute + attemptTimeout)
		check(t, c, RetryPending, 1)
		advance(time.Second)
		w := check(t, c, Succeeded, 2)
		if w.LastAttemptAt.Sub(w.StartedAt) != attemptTimeout+time.Second || w.ReportRef != "test/retry" {
			t.Fatal(w)
		}
	})
}
