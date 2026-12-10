package controller

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
)

func TestFilterAndSummarizeEventUpdates(t *testing.T) {
	var out bytes.Buffer
	options := LogOptions{SkipInfo: true, Dedup: true, Window: time.Minute, MaxKeys: 2}
	l := newEventLog(zerolog.New(&out).Level(zerolog.InfoLevel), options)
	now := time.Unix(100, 0)
	l.now = func() time.Time { return now }

	normal := &eventsv1.Event{Type: "Normal", Reason: "Scheduled"}
	l.observe(normal, "add", false)
	l.observe(normal, "update", false)
	if len(l.active) != 0 || out.Len() != 0 {
		t.Fatal("filtered Normal Event was logged or tracked")
	}

	warning := &eventsv1.Event{Type: "Warning", Reason: "Failed", Note: "image absent", ReportingController: "kubelet"}
	warning.Name = "first-event"
	warning.Regarding.Name = "proof"
	l.observe(warning, "add", false)
	update := warning.DeepCopy()
	update.Series = &eventsv1.EventSeries{Count: 6}
	now = now.Add(15 * time.Second)
	l.observe(update, "update", false)
	another := update.DeepCopy()
	another.Name = "another-event"
	another.UID = "another-uid"
	another.Series.Count = 9
	l.observe(another, "add", false)
	if lines := bytes.Count(out.Bytes(), []byte("\n")); lines != 1 {
		t.Fatalf("got %d lines before expiry, want 1", lines)
	}

	now = now.Add(45 * time.Second)
	l.expire(now)
	l.observe(warning, "update", false)
	l.flush()
	type record struct {
		Message        string
		EventName      string `json:"event_name"`
		Count, Repeats int
	}
	var records []record
	decoder := json.NewDecoder(bytes.NewReader(out.Bytes()))
	for decoder.More() {
		var line record
		if err := decoder.Decode(&line); err != nil {
			t.Fatal(err)
		}
		records = append(records, line)
	}
	if len(records) != 3 || records[0].Message != "Kubernetes Event" || records[2].Message != "Kubernetes Event" {
		t.Fatalf("unexpected sequence: %s", out.Bytes())
	}
	summary := records[1]
	if summary.Message != "Event repeats" || summary.EventName != another.Name || summary.Count != 9 || summary.Repeats != 2 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestKeyLimitFlushAndDistinctReporters(t *testing.T) {
	var out bytes.Buffer
	l := newEventLog(zerolog.New(&out), LogOptions{Dedup: true, Window: time.Hour, MaxKeys: 1})
	e := &eventsv1.Event{Type: "Warning", ReportingController: "scheduler"}
	l.observe(e, "add", true)
	l.observe(e, "update", false)
	other := e.DeepCopy()
	other.ReportingController = "kubelet"
	l.observe(other, "add", false)
	if len(l.active) != 1 || l.active[keyFor(other)] == nil || !bytes.Contains(out.Bytes(), []byte(`"repeats":1`)) {
		t.Fatalf("eviction lost the pending summary: %s", out.Bytes())
	}
	out.Reset()
	l.observe(other, "update", false)
	l.flush()
	l.flush()
	if bytes.Count(out.Bytes(), []byte("Event repeats")) != 1 || len(l.active) != 0 {
		t.Fatalf("flush did not emit exactly once: %s", out.Bytes())
	}
}

func TestFilterAndDedupDisabled(t *testing.T) {
	var out bytes.Buffer
	l := newEventLog(zerolog.New(&out), LogOptions{})
	e := &eventsv1.Event{Type: "Normal"}
	l.observe(e, "add", true)
	l.observe(e, "update", false)
	if !bytes.Contains(out.Bytes(), []byte(`"level":"info"`)) || !bytes.Contains(out.Bytes(), []byte(`"level":"debug"`)) {
		t.Fatalf("expected both deliveries: %s", out.Bytes())
	}
}
