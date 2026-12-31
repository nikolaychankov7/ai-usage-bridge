package agyquota

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

func TestParseUsageGeminiAndThirdParty(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	raw := []byte(`{
		"conversation_id": "secret-conversation-id",
		"status": "SUCCESS",
		"response": "ignored text",
		"duration_seconds": 1,
		"num_turns": 0,
		"usage": {"input_tokens": 123},
		"command": {
			"name": "usage",
			"data": {
				"description": "Account quota",
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{"id": "gemini-5h", "window": "5h", "remaining_fraction": 0.43, "reset_time": "2026-12-31T15:00:00Z"},
							{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.70, "reset_time": "2027-01-04T12:00:00Z"}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{"id": "3p-5h", "window": "5h", "remaining_fraction": 1.0, "reset_time": "1970-01-01T00:00:00Z"},
							{"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.25, "reset_time": "2027-01-05T00:00:00Z"}
						]
					}
				]
			}
		}
	}`)
	obs, err := parseUsage(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Source != quota.AgyUsage || obs.Scope != quota.Subscription || obs.Reason != "" {
		t.Fatalf("unexpected obs header: %+v", obs)
	}
	if len(obs.Windows) != 4 {
		t.Fatalf("expected 4 windows, got %d: %+v", len(obs.Windows), obs.Windows)
	}
	status := quota.Normalize(quota.Antigravity, obs.Source, obs, nil, now)
	if status.Capability != quota.Native || status.Status != quota.Available {
		t.Fatalf("unexpected normalized status: %+v", status)
	}
	found := map[quota.WindowID]quota.Window{}
	for _, w := range status.Windows {
		found[w.ID] = w
	}
	if got := *found[quota.FiveHour].RemainingPercent; math.Abs(got-43) > 1e-9 {
		t.Fatalf("expected 43%% remaining for gemini-5h, got %v", got)
	}
	if got := *found[quota.Weekly].RemainingPercent; math.Abs(got-70) > 1e-9 {
		t.Fatalf("expected 70%% remaining for gemini-weekly, got %v", got)
	}
	if found[quota.ThirdPartyFiveHour].ResetAt != nil {
		t.Fatalf("epoch reset time should be dropped, got %v", found[quota.ThirdPartyFiveHour].ResetAt)
	}
	if got := *found[quota.ThirdPartyWeekly].RemainingPercent; math.Abs(got-25) > 1e-9 {
		t.Fatalf("expected 25%% remaining for 3p-weekly, got %v", got)
	}
}

func TestParseUsageRejectsUnexpectedEnvelopes(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"non-zero turns": `{"status":"SUCCESS","num_turns":1,"command":{"name":"usage","data":{"groups":[]}}}`,
		"wrong command":  `{"status":"SUCCESS","num_turns":0,"command":{"name":"help","data":{"groups":[]}}}`,
		"failed status":  `{"status":"ERROR","num_turns":0,"command":{"name":"usage","data":{"groups":[]}}}`,
		"bad fraction":   `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":1.5}]}]}}}`,
		"bad reset time": `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.5,"reset_time":"not-a-time"}]}]}}}`,
		"invalid json":   `{`,
		"trailing data":  `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[]}}} {}`,
		"empty output":   ``,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			obs, err := parseUsage([]byte(body), now)
			if err != nil || obs.Reason != quota.Malformed {
				t.Fatalf("%s: expected malformed reason, got obs=%+v err=%v", name, obs, err)
			}
		})
	}
	// Unknown/renamed buckets yield no_observation instead of silently inventing values.
	unknownBuckets := `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Future Model","buckets":[{"id":"future-daily","window":"daily","remaining_fraction":0.5}]}]}}}`
	obs, err := parseUsage([]byte(unknownBuckets), now)
	if err != nil || obs.Reason != quota.NoObservation || len(obs.Windows) != 0 {
		t.Fatalf("unknown buckets: expected no_observation, got obs=%+v err=%v", obs, err)
	}
}

func TestObserveMissingAndErrors(t *testing.T) {
	p, err := New("/usr/local/bin/agy", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.run = func(context.Context) ([]byte, error) { return nil, os.ErrNotExist }
	obs, err := p.Observe(t.Context())
	if err != nil || obs.Reason != quota.Unavailable {
		t.Fatalf("expected unavailable, got obs=%+v err=%v", obs, err)
	}
	p.run = func(context.Context) ([]byte, error) { return nil, errors.New("boom") }
	if _, err := p.Observe(t.Context()); err == nil {
		t.Fatal("expected read failure")
	}
	if _, err := New("relative/agy", t.TempDir()); err == nil {
		t.Fatal("expected config error for relative executable")
	}
}

func TestObserveStopsOversizedOutput(t *testing.T) {
	home := t.TempDir()
	p, err := New("/usr/bin/yes", home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	obs, err := p.Observe(ctx)
	if err != nil || obs.Reason != quota.Malformed || ctx.Err() != nil {
		t.Fatalf("oversized read was not rejected promptly: %+v %v", obs, err)
	}
}

func TestObserveReportsMissingUsageCommand(t *testing.T) {
	for script, want := range map[string]quota.Reason{
		`echo 'Error: unexpected argument "usage".' >&2; exit 2`: quota.SourceUnsupported,
		`echo 'panic: synthetic' >&2; exit 2`:                    quota.ReadFailed,
	} {
		path := filepath.Join(t.TempDir(), "agy")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		p, err := New(path, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		obs, err := p.Observe(t.Context())
		status := quota.Normalize(quota.Antigravity, quota.AgyUsage, obs, err, time.Now())
		if status.Reason != want {
			t.Errorf("%s: got %q, want %q", script, status.Reason, want)
		}
	}
}
