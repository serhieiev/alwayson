// Package analyzer processes new Kubernetes Warning deliveries off the informer callback.
package analyzer

import (
	"context"
	"errors"
	"fmt"
	"math"

	"strconv"
	"time"

	"alwayson-rebuild/internal/controller"
	"alwayson-rebuild/internal/gemini"
	"alwayson-rebuild/internal/issue"
	"alwayson-rebuild/internal/usage"
	"alwayson-rebuild/internal/xray"
	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/client-go/util/workqueue"
)

type Options struct {
	Server, Map, Workspace, Model string
	Warning, Critical             float64
	DecisionTimeout               time.Duration
}

type DecideFunc func(context.Context, string) (gemini.Decision, error)

type Analyzer struct {
	opts   Options
	client xray.ToolCaller
	decide DecideFunc
	log    zerolog.Logger
	Issues issue.Store
}

func New(opts Options, client xray.ToolCaller, decide DecideFunc, log zerolog.Logger) (*Analyzer, error) {
	if !(0 <= opts.Warning && opts.Warning < opts.Critical && opts.Critical <= 1) || opts.DecisionTimeout <= 0 {
		return nil, errors.New("require 0 <= threshold-warning < threshold-critical <= 1 and positive decision-timeout")
	}
	return &Analyzer{opts: opts, client: client, decide: decide, log: log}, nil
}

// Start returns a nonblocking enqueue function and a stop function that joins the
// worker before its MCP sessions are closed. Queued cache objects are read-only.
func (a *Analyzer) Start(parent context.Context) (func(*eventsv1.Event), func()) {
	ctx, cancel := context.WithCancel(parent)
	queue := workqueue.NewTyped[*eventsv1.Event]()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			e, stop := queue.Get()
			if stop {
				return
			}
			a.ingest(ctx, e)
			queue.Done(e)
		}
	}()
	return queue.Add, func() { cancel(); queue.ShutDown(); <-done }
}

func (a *Analyzer) service(ctx context.Context, e *eventsv1.Event) (xray.Service, error) {
	var svc xray.Service
	var err error
	for _, name := range xray.ServiceNames(e.Regarding.Kind, e.Regarding.Name) {
		svc, err = xray.LookupService(ctx, a.client, a.opts.Server, a.opts.Map, name)
		if !errors.Is(err, xray.ErrServiceNotFound) {
			break
		}
	}
	if ns, ok := svc.Attrs["namespace"].(string); err == nil && ok && ns != "" && ns != e.Regarding.Namespace {
		return xray.Service{}, xray.ErrServiceNotFound
	}
	return svc, err
}

func (a *Analyzer) ingest(ctx context.Context, e *eventsv1.Event) {
	if e.Type != "Warning" || e.Regarding.Name == "" {
		return
	}
	log := a.log.With().Str("event_uid", string(e.UID)).Str("event_name", e.Name).
		Str("resource_version", e.ResourceVersion).Str("object", e.Regarding.Name).Str("reason", e.Reason).Logger()
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	svc, err := a.service(readCtx, e)
	cancel()
	if errors.Is(err, xray.ErrServiceNotFound) {
		log.Debug().Msg("no catalog service for Warning")
		return
	}
	if err != nil {
		log.Warn().Err(err).Msg("service lookup failed")
		return
	}
	log = log.With().Str("service", svc.Title).Str("qn", svc.QN).Logger()
	blast, err := strconv.ParseFloat(fmt.Sprint(svc.Attrs["blast_radius"]), 64)
	known := err == nil && !math.IsNaN(blast) && blast >= 0 && blast <= 1
	attrs := map[string]string{"type": "event", "about": svc.Title, "workspace": a.opts.Workspace, "event_uid": string(e.UID), "event_name": e.Name}
	count := controller.EventCount(e)
	evidence := fmt.Sprintf("Service %s. %s %s/%s. %s (count %d): %s", svc.Title, e.Regarding.Kind, e.Regarding.Namespace, e.Regarding.Name, e.Reason, count, e.Note)
	a.remember(ctx, log, "Warning "+e.Name, evidence, "7d", attrs)
	if !known || blast < a.opts.Warning {
		log.Info().Bool("blast_known", known).Msg("Warning below issue threshold or missing blast radius")
		return
	}
	start := issue.FromBlast(blast, a.opts.Warning, a.opts.Critical)
	key := issue.Key{ServiceQN: svc.QN, Reason: e.Reason, Kind: e.Regarding.Kind, Namespace: e.Regarding.Namespace, Object: e.Regarding.Name, ObjectUID: string(e.Regarding.UID)}
	observation := issue.Observation{Name: e.Name, UID: string(e.UID), Revision: e.ResourceVersion, Note: e.Note, Count: count}
	i, opened := a.Issues.OpenOrAppend(key, observation, start, svc)
	log = log.With().Str("issue_id", i.ID).Logger()
	if !opened {
		log.Info().Int32("count", count).Int("observations", len(i.Events)).Msg("Warning appended to open issue")
		return
	}
	log.Info().Float64("blast_radius", blast).Str("starting_severity", string(start)).Msg("issue opened")
	a.decideIssue(ctx, log, &i, evidence)
	i.PendingReflection = i.Severity != issue.Critical
	a.Issues.SaveDecision(key, i)
	if !i.PendingReflection {
		log.Warn().Bool("announce", true).Msg("critical issue")
	}
	attrs["type"] = "issue"
	attrs["issue_id"] = i.ID
	attrs["severity"] = string(i.Severity)
	attrs["starting_severity"] = string(i.Starting)
	attrs["status"] = "open"
	text := fmt.Sprintf("%s. Open issue %s; starting=%s, final=%s, verdict=%s, fallback=%s.", evidence, i.ID, i.Starting, i.Severity, i.Verdict, i.Fallback)
	a.remember(ctx, log, "Issue "+i.ID+" for "+e.Name, text, "30d", attrs)
}

func (a *Analyzer) remember(ctx context.Context, log zerolog.Logger, title, text, ttl string, attrs map[string]string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := xray.Remember(ctx, a.client, a.opts.Server, title, text, ttl, attrs); err != nil {
		log.Warn().Err(err).Str("note_type", attrs["type"]).Msg("X-Ray memory write failed")
	} else {
		log.Info().Str("note_type", attrs["type"]).Msg("X-Ray note remembered")
	}
}

func (a *Analyzer) decideIssue(ctx context.Context, log zerolog.Logger, i *issue.Issue, evidence string) {
	begin := time.Now()
	if a.decide == nil {
		i.Fallback = "decision disabled"
	} else {
		ctx, cancel := context.WithTimeout(ctx, a.opts.DecisionTimeout)
		defer cancel()
		verdict, err := a.decide(ctx, evidence)
		severity, valid := issue.ParseSeverity(verdict.Choice)
		var capped *usage.CapError
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
			i.Fallback = "decision timeout"
		case errors.As(err, &capped):
			i.Fallback = capped.Error()
		case err != nil:
			i.Fallback = "Decisions API call failed"
		case !valid:
			i.Fallback = "invalid verdict"
		default:
			i.Verdict = verdict.Choice
			i.Probability = verdict.Probability
			i.Severity = issue.Clamp(i.Starting, severity)
		}
	}
	line := log.Info().Str("component", "decision").Str("model", a.opts.Model).
		Str("starting_severity", string(i.Starting)).Str("final_severity", string(i.Severity)).
		Str("fallback", i.Fallback).Dur("latency", time.Since(begin))
	if i.Verdict != "" {
		line.Str("verdict", i.Verdict).Float64("probability", i.Probability).Bool("clamped", i.Verdict != string(i.Severity))
	}
	line.Msg("issue decision")
}
