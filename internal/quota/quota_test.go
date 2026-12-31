package quota

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	at := time.Date(2026, 12, 10, 14, 0, 0, 0, time.FixedZone("local", 7200))
	used, zero := 25.0, 0.0
	obs := Observation{
		Scope: Subscription, ObservedAt: at, MaxAge: 5 * time.Minute,
		Windows: []WindowObservation{
			{ID: Secondary, RemainingPercent: &zero, Evidence: Reported},
			{ID: Primary, UsedPercent: &used, ResetAt: at.Add(time.Minute), Evidence: Reported},
		},
	}
	got := Normalize(Codex, CodexAppServer, obs, nil, at)
	if got.Capability != Native || got.Status != Limited || got.ObservedAt.Location() != time.UTC ||
		!got.FreshUntil.Equal(at.Add(5*time.Minute)) || got.Windows[0].ID != Primary ||
		*got.Windows[0].RemainingPercent != 75 || *got.Windows[1].UsedPercent != 100 ||
		!got.Windows[0].FreshUntil.Equal(at.Add(time.Minute)) || got.Windows[1].ResetAt != nil {
		t.Fatalf("unexpected observation: %+v", got)
	}
	obs.Windows[0], obs.Windows[1] = obs.Windows[1], obs.Windows[0]
	if reordered := Normalize(Codex, CodexAppServer, obs, nil, at); !reflect.DeepEqual(got, reordered) {
		t.Fatal("input order affected normalized result")
	}
	reset := Normalize(Codex, CodexAppServer, obs, nil, at.Add(time.Minute))
	if reset.Windows[0].Status != Stale || reset.Windows[0].UsedPercent != nil ||
		reset.Windows[0].ResetAt == nil || reset.Windows[1].Status != Limited {
		t.Fatal("reset should expire only the affected window")
	}
	expired := Normalize(Codex, CodexAppServer, obs, nil, at.Add(5*time.Minute))
	if expired.Status != Stale || expired.Windows[1].RemainingPercent != nil {
		t.Fatal("all percentages must expire at the observation deadline")
	}
}

func TestWindowObservedBeforeItsObservation(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	used := 25.0
	obs := Observation{
		ObservedAt: at, MaxAge: 5 * time.Minute,
		Windows: []WindowObservation{
			{ID: FiveHour, UsedPercent: &used, Evidence: Reported},
			{ID: Weekly, ObservedAt: at.Add(-4 * time.Minute), UsedPercent: &used, Evidence: Reported},
		},
	}
	got := Normalize(Claude, ClaudeUsageReport, obs, nil, at.Add(time.Minute))
	if got.Windows[0].Status != Available || !got.Windows[0].FreshUntil.Equal(at.Add(5*time.Minute)) ||
		got.Windows[1].Status != Stale || got.Windows[1].UsedPercent != nil ||
		!got.Windows[1].FreshUntil.Equal(at.Add(time.Minute)) {
		t.Fatalf("an older window must expire on its own: %+v", got.Windows)
	}
	obs.Windows[1].ObservedAt = at.Add(time.Second)
	got = Normalize(Claude, ClaudeUsageReport, obs, nil, at.Add(time.Minute))
	if got.Windows[1].Status != Error || got.Windows[1].Reason != Malformed || got.Windows[0].Status != Available {
		t.Fatalf("a window cannot be newer than its observation: %+v", got.Windows)
	}
}

func TestUnavailableQuota(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	zero, nan, negative, overflow := 0.0, math.NaN(), -1.0, 101.0
	cases := []struct {
		name   string
		window WindowObservation
		status Status
		reason Reason
	}{
		{"missing percentage", WindowObservation{Evidence: Reported}, Unknown, NoObservation},
		{"unverified percentage", WindowObservation{UsedPercent: &zero}, Unknown, NoObservation},
		{"estimated", WindowObservation{RemainingPercent: &zero, Evidence: Estimated}, Unknown, ""},
		{"non-finite", WindowObservation{UsedPercent: &nan, Evidence: Reported}, Error, Malformed},
		{"negative", WindowObservation{RemainingPercent: &negative, Evidence: Reported}, Error, Malformed},
		{"overflow", WindowObservation{UsedPercent: &overflow, Evidence: Reported}, Error, Malformed},
		{"inconsistent", WindowObservation{UsedPercent: &zero, RemainingPercent: &zero, Evidence: Reported}, Error, Malformed},
		{"expired reset", WindowObservation{ResetAt: at.Add(-time.Hour), UsedPercent: &zero, Evidence: Reported}, Stale, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.window.ID = FiveHour
			obs := Observation{ObservedAt: at, MaxAge: time.Minute, Windows: []WindowObservation{tc.window}}
			p := Normalize(Claude, ClaudeUsageReport, obs, nil, at)
			w := p.Windows[0]
			if p.Status != tc.status || w.Reason != tc.reason {
				t.Fatalf("unexpected state: %+v", w)
			}
			if tc.window.Evidence == Estimated {
				if w.Evidence != Estimated || w.RemainingPercent == nil {
					t.Fatal("estimate needs its provenance")
				}
			} else if w.UsedPercent != nil || w.RemainingPercent != nil {
				t.Fatal("unusable percentage leaked")
			}
		})
	}
}

func TestMalformedAndRedactedObservations(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	const private = "private-provider-data"
	cases := []struct {
		obs    Observation
		err    error
		status Status
		reason Reason
	}{
		{obs: Observation{}, status: Unknown, reason: NoObservation},
		{obs: Observation{Reason: NoSession}, status: Unknown, reason: NoSession},
		{obs: Observation{Reason: Unavailable}, status: Unknown, reason: Unavailable},
		{err: errors.New(private), status: Error, reason: ReadFailed},
		{obs: Observation{Reason: private}, status: Error, reason: Malformed},
		{obs: Observation{Windows: []WindowObservation{{ID: Primary}}}, status: Unknown, reason: NoObservation},
		{obs: Observation{ObservedAt: at, Windows: []WindowObservation{{ID: Primary}}}, status: Error, reason: Malformed},
		{obs: Observation{ObservedAt: at.Add(time.Second), MaxAge: time.Minute, Windows: []WindowObservation{{ID: Primary}}}, status: Error, reason: Malformed},
		{obs: Observation{ObservedAt: at, MaxAge: time.Minute, Windows: []WindowObservation{{ID: Primary}, {ID: Primary}}}, status: Error, reason: Malformed},
		{obs: Observation{ObservedAt: at, MaxAge: time.Minute, Windows: []WindowObservation{{ID: private}}}, status: Error, reason: Malformed},
	}
	for _, tc := range cases {
		p := Normalize(Codex, CodexAppServer, tc.obs, tc.err, at)
		raw, err := json.Marshal(p)
		if err != nil || strings.Contains(string(raw), private) || p.Status != tc.status ||
			p.Reason != tc.reason || p.Windows != nil || p.ObservedAt != nil {
			t.Fatalf("unexpected observation: %s (%v)", raw, err)
		}
	}
	p := Normalize(Codex, private, Observation{}, nil, at)
	if p.Status != Unknown || p.Capability != Unsupported || p.Source != "" {
		t.Fatalf("unknown source published: %+v", p)
	}
}

func TestUsageReportIsOnlyAClaudeSource(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	used := 41.0
	obs := Observation{ObservedAt: at, MaxAge: time.Minute, Windows: []WindowObservation{{ID: Weekly, UsedPercent: &used, Evidence: Estimated}}}
	if p := Normalize(Claude, ClaudeUsageReport, obs, nil, at); p.Capability != Native || p.Windows[0].UsedPercent == nil {
		t.Fatalf("Claude: %+v", p)
	}
	if p := Normalize(Codex, ClaudeUsageReport, obs, nil, at); p.Capability != Unsupported || p.Windows != nil {
		t.Fatalf("Codex: %+v", p)
	}
}
