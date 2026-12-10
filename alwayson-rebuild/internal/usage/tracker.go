// Package usage enforces local per-model limits. All calendar windows use UTC.
package usage

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Limits struct {
	RPM int64   `json:"rpm"`
	TPM int64   `json:"tpm"`
	RPD int64   `json:"rpd"`
	VPD float64 `json:"vpd"`
	CPD float64 `json:"cpd"`
}

func Parse(specs []string, models []string) (map[string]Limits, error) {
	defaults := Limits{RPM: 20, TPM: 200000, RPD: 500, VPD: 30}
	type setting struct{ model, key, value string }
	var settings []setting
	for _, spec := range specs {
		name, rest, ok := strings.Cut(spec, "=")
		name = strings.TrimPrefix(strings.TrimSpace(name), "models/")
		if !ok || name == "" {
			return nil, fmt.Errorf("expected model=key:value in %q", spec)
		}
		for _, field := range strings.Split(rest, ",") {
			key, value, ok := strings.Cut(strings.TrimSpace(field), ":")
			if !ok {
				return nil, fmt.Errorf("invalid limit %q", field)
			}
			settings = append(settings, setting{name, key, value})
		}
	}
	apply := func(l Limits, s setting) (Limits, error) {
		switch s.key {
		case "rpm", "tpm", "rpd":
			n, err := strconv.ParseInt(s.value, 10, 64)
			if err != nil || n < 0 {
				return l, fmt.Errorf("invalid %s limit %q", s.key, s.value)
			}
			switch s.key {
			case "rpm":
				l.RPM = n
			case "tpm":
				l.TPM = n
			case "rpd":
				l.RPD = n
			}
		case "vpd", "cpd":
			n, err := strconv.ParseFloat(s.value, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
				return l, fmt.Errorf("invalid %s limit %q", s.key, s.value)
			}
			if s.key == "vpd" {
				l.VPD = n
			} else {
				l.CPD = n
			}
		default:
			return l, fmt.Errorf("unknown limit %q (use rpm,tpm,rpd,vpd,cpd)", s.key)
		}
		return l, nil
	}
	var err error
	for _, s := range settings {
		if s.model == "*" || s.model == "default" {
			defaults, err = apply(defaults, s)
			if err != nil {
				return nil, err
			}
		}
	}
	limits := map[string]Limits{}
	for _, model := range models {
		limits[strings.TrimPrefix(model, "models/")] = defaults
	}
	for _, s := range settings {
		if s.model == "*" || s.model == "default" {
			continue
		}
		l, ok := limits[s.model]
		if !ok {
			l = defaults
		}
		limits[s.model], err = apply(l, s)
		if err != nil {
			return nil, err
		}
	}
	return limits, nil
}

type Counts struct {
	Requests     int64   `json:"requests"`
	Tokens       int64   `json:"tokens"`
	Blocked      int64   `json:"blocked"`
	VoiceSeconds float64 `json:"voice_seconds"`
	EstimatedUSD float64 `json:"estimated_usd"`
}

func (c *Counts) add(d Counts) {
	c.Requests += d.Requests
	c.Tokens += d.Tokens
	c.Blocked += d.Blocked
	c.VoiceSeconds += d.VoiceSeconds
	c.EstimatedUSD += d.EstimatedUSD
}

type CapError struct {
	Model, Limit string
	Reset        time.Time
}

func (e *CapError) Error() string {
	return fmt.Sprintf("%s %s cap reached, resets at %s", e.Model, e.Limit, e.Reset.Format(time.RFC3339))
}

type ModelView struct {
	Model   string `json:"model"`
	Limits  Limits `json:"limits"`
	Minute  Counts `json:"minute"`
	Day     Counts `json:"day"`
	LastCap string `json:"last_cap,omitempty"`
}
type Snapshot struct {
	Workspace   string      `json:"workspace"`
	Date        string      `json:"date"`
	MinuteReset time.Time   `json:"minute_reset"`
	DayReset    time.Time   `json:"day_reset"`
	Storage     string      `json:"storage"`
	Models      []ModelView `json:"models"`
}
type key struct{ Model, Date string }
type Tracker struct {
	mu          sync.Mutex
	now         func() time.Time
	workspace   string
	limits      map[string]Limits
	minuteStart time.Time
	minutes     map[string]Counts
	days        map[key]Counts
	dirty       map[key]bool
	lastCap     map[string]string
	storage     string
}

func New(workspace string, limits map[string]Limits) *Tracker {
	return &Tracker{workspace: workspace, limits: limits, now: time.Now, days: map[key]Counts{}, dirty: map[key]bool{}, lastCap: map[string]string{}, storage: "Memory only"}
}
func (t *Tracker) clock() time.Time {
	now := t.now().UTC()
	start := now.Truncate(time.Minute)
	if !start.Equal(t.minuteStart) {
		t.minuteStart = start
		t.minutes = map[string]Counts{}
	}
	return now
}
func (t *Tracker) add(model string, now time.Time, c Counts) {
	k := key{model, now.Format(time.DateOnly)}
	day, min := t.days[k], t.minutes[model]
	day.add(c)
	min.add(c)
	t.days[k], t.minutes[model] = day, min
	t.dirty[k] = true
}
func (t *Tracker) cap(model string, now time.Time, admission bool) error {
	l := t.limits[model]
	min := t.minutes[model]
	day := t.days[key{model, now.Format(time.DateOnly)}]
	reset := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
	var limit string
	switch {
	case admission && l.RPD > 0 && day.Requests >= l.RPD:
		limit = "rpd"
	case l.VPD > 0 && day.VoiceSeconds >= 60*l.VPD:
		limit = "vpd"
	case l.CPD > 0 && day.EstimatedUSD >= l.CPD:
		limit = "cpd"
	case admission && l.RPM > 0 && min.Requests >= l.RPM:
		limit = "rpm"
		reset = t.minuteStart.Add(time.Minute)
	case l.TPM > 0 && min.Tokens >= l.TPM:
		limit = "tpm"
		reset = t.minuteStart.Add(time.Minute)
	default:
		return nil
	}
	err := &CapError{model, limit, reset}
	t.lastCap[model] = err.Error()
	t.add(model, now, Counts{Blocked: 1})
	return err
}

// Begin checks and reserves the request under one lock, including concurrent callers.
func (t *Tracker) Begin(model string) error {
	if t == nil {
		return nil
	}
	model = strings.TrimPrefix(model, "models/")
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	if err := t.cap(model, now, true); err != nil {
		return err
	}
	t.add(model, now, Counts{Requests: 1})
	return nil
}

// Tokens accounts for reported usage once. Prices are illustrative lab estimates per million tokens.
func (t *Tracker) Tokens(model string, input, output, total int64) {
	if t == nil {
		return
	}
	model = strings.TrimPrefix(model, "models/")
	total = max(total, input+output)
	if total <= 0 {
		return
	}
	inRate, outRate := 0.15, 0.60
	if strings.Contains(model, "flash-lite") {
		inRate, outRate = 0.05, 0.20
	}
	cost := (float64(input)*inRate + float64(total-input)*outRate) / 1e6
	t.mu.Lock()
	defer t.mu.Unlock()
	t.add(model, t.clock(), Counts{Tokens: total, EstimatedUSD: cost})
}
func (t *Tracker) VoiceTime(model string, elapsed time.Duration, check bool) error {
	if t == nil {
		return nil
	}
	model = strings.TrimPrefix(model, "models/")
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	if elapsed > 0 {
		t.add(model, now, Counts{VoiceSeconds: elapsed.Seconds(), EstimatedUSD: elapsed.Minutes() * 0.01})
	}
	if check {
		return t.cap(model, now, false)
	}
	return nil
}
func (t *Tracker) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{Storage: "Memory only", Models: []ModelView{}}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	date := now.Format(time.DateOnly)
	out := Snapshot{Workspace: t.workspace, Date: date, MinuteReset: t.minuteStart.Add(time.Minute), DayReset: now.Truncate(24 * time.Hour).Add(24 * time.Hour), Storage: t.storage, Models: []ModelView{}}
	names := make([]string, 0, len(t.limits))
	for model := range t.limits {
		names = append(names, model)
	}
	slices.Sort(names)
	for _, model := range names {
		out.Models = append(out.Models, ModelView{model, t.limits[model], t.minutes[model], t.days[key{model, date}], t.lastCap[model]})
	}
	return out
}
