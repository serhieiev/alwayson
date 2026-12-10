package usage

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentCallsReserveOnceAndWindowsReset(t *testing.T) {
	limits, err := Parse([]string{"m=rpm:1,rpd:2", "default=tpm:0"}, []string{"m", "other"})
	if err != nil {
		t.Fatal(err)
	}
	if limits["m"].TPM != 0 || limits["other"].RPM != 20 {
		t.Fatal(limits)
	}
	tracker := New("test", limits)
	now := time.Date(2026, 12, 10, 23, 58, 50, 0, time.UTC)
	tracker.now = func() time.Time { return now }
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if tracker.Begin("models/m") == nil {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	row := tracker.Snapshot().Models[0]
	if admitted.Load() != 1 || row.Day.Requests != 1 || row.Day.Blocked != 23 {
		t.Fatal(row)
	}
	if err := tracker.Begin("other"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := tracker.Begin("m"); err != nil {
		t.Fatal(err)
	}
	var capErr *CapError
	if err := tracker.Begin("m"); !errors.As(err, &capErr) || capErr.Limit != "rpd" || capErr.Reset.Day() != 11 || capErr.Reset.Hour() != 0 {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := tracker.Begin("m"); err != nil {
		t.Fatal(err)
	}
}

func TestTokenVoiceAndCostBudgets(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want string
	}{{"m=tpm:10", "tpm"}, {"m=vpd:0.1", "vpd"}, {"m=cpd:0.000001", "cpd"}} {
		limits, err := Parse([]string{tc.spec}, []string{"m"})
		if err != nil {
			t.Fatal(err)
		}
		tracker := New("test", limits)
		tracker.Tokens("m", 4, 6, 10)
		tracker.VoiceTime("m", 6*time.Second, false)
		var capErr *CapError
		if err := tracker.Begin("m"); !errors.As(err, &capErr) || capErr.Limit != tc.want {
			t.Fatalf("%s: %v", tc.spec, err)
		}
	}
	for _, bad := range []string{"m=rpm:-1", "m=nope:1", "m=cpd:NaN", "m=vpd:Inf", "m=rpd:foo"} {
		if _, err := Parse([]string{bad}, nil); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
