package codexquota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const (
	initResponse    = `{"id":1,"result":{"userAgent":"synthetic-cli"}}` + "\n"
	accountResponse = `{"id":2,"result":{"account":{"type":"chatgpt","email":"synthetic@example.test"},"requiresOpenaiAuth":true}}` + "\n"
)

var sampledAt = time.Date(2026, 12, 10, 19, 0, 0, 0, time.UTC)

func TestReadObservation(t *testing.T) {
	olderReset := sampledAt.Add(time.Minute)
	reset, err := olderReset.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"rateLimits": map[string]any{"primary": map[string]int{"usedPercent": 1}},
		"rateLimitsByLimitId": map[string]any{
			"codex": map[string]any{
				"limitId":   "codex",
				"primary":   map[string]any{"usedPercent": 31, "windowDurationMins": 300, "resetsAt": olderReset.Unix()},
				"secondary": map[string]any{"usedPercent": 100, "windowDurationMins": 10080, "resetsAt": nil},
			},
			"synthetic-other": map[string]any{"primary": map[string]int{"usedPercent": 2}},
		},
		"rateLimitResetCredits": map[string]any{"availableCount": 11},
		"accountId":             "synthetic-account",
	})
	if err != nil {
		t.Fatal(err)
	}

	transcript := initResponse + accountResponse +
		`{"method":"account/rateLimits/updated","params":{"primary":{"usedPercent":1}}}` + "\n" +
		`{"id":3,"result":` + string(payload) + "}\n"
	var sent bytes.Buffer
	obs, err := readObservation(&sent, strings.NewReader(transcript), func() time.Time { return sampledAt })
	p := quota.Normalize(quota.Codex, quota.CodexAppServer, obs, err, sampledAt)
	if p.Status != quota.Limited || p.Scope != quota.Subscription || p.Capability != quota.Native ||
		p.ObservedAt == nil || !p.ObservedAt.Equal(sampledAt) || len(p.Windows) != 2 {
		t.Fatalf("unexpected normalized sample: %+v", p)
	}
	primary, secondary := p.Windows[0], p.Windows[1]
	if primary.ID != quota.Primary || primary.Status != quota.Available || primary.Evidence != quota.Reported ||
		primary.DurationSeconds != 18000 || primary.UsedPercent == nil || *primary.UsedPercent != 31 ||
		primary.RemainingPercent == nil || *primary.RemainingPercent != 69 ||
		primary.ResetAt == nil || !primary.ResetAt.Equal(olderReset) ||
		primary.FreshUntil == nil || !primary.FreshUntil.Equal(olderReset) {
		t.Fatalf("unexpected primary window: %+v", primary)
	}
	if secondary.ID != quota.Secondary || secondary.Status != quota.Limited || secondary.DurationSeconds != 604800 ||
		secondary.ResetAt != nil || secondary.RemainingPercent == nil || *secondary.RemainingPercent != 0 ||
		secondary.FreshUntil == nil || !secondary.FreshUntil.Equal(sampledAt.Add(maxAge)) {
		t.Fatalf("unexpected secondary window: %+v", secondary)
	}
	expired := quota.Normalize(quota.Codex, quota.CodexAppServer, obs, err, olderReset)
	if p := expired.Windows[0]; p.Status != quota.Stale || p.UsedPercent != nil || p.RemainingPercent != nil {
		t.Fatalf("reset boundary did not expire usage: %+v", p)
	}

	encoded, err := json.Marshal(p)
	if err != nil || !bytes.Contains(encoded, reset) {
		t.Fatalf("sanitized sample did not retain UTC reset: %v", err)
	}
	for _, forbidden := range []string{"synthetic", "accountId", "credits", "limitId", "userAgent"} {
		if bytes.Contains(encoded, []byte(forbidden)) {
			t.Fatalf("sanitized sample included %q", forbidden)
		}
	}

	requests := json.NewDecoder(&sent)
	for _, want := range []struct {
		method string
		id     int
		params string
	}{
		{"initialize", 1, ""},
		{"initialized", 0, ""},
		{"account/read", 2, `{"refreshToken":false}`},
		{"account/rateLimits/read", 3, ""},
	} {
		var got struct {
			Method string          `json:"method"`
			ID     int             `json:"id"`
			Params json.RawMessage `json:"params"`
		}
		if err := requests.Decode(&got); err != nil || got.Method != want.method || got.ID != want.id ||
			want.id != 1 && string(got.Params) != want.params {
			t.Fatalf("expected %s request, got %+v (%v)", want.method, got, err)
		}
		if want.id == 1 && !bytes.Contains(got.Params, []byte(`"explicitGatewayOauth":true`)) {
			t.Fatal("initialization must opt out of automatic gateway login")
		}
	}
	var next json.RawMessage
	if requests.Decode(&next) != io.EOF {
		t.Fatal("adapter sent another request")
	}
}

func TestReadObservationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, transcript string
		reason           quota.Reason
		err              error
	}{
		{"no session", initResponse + `{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`, quota.NoSession, nil},
		{"API key", initResponse + `{"id":2,"result":{"account":{"type":"apiKey"},"requiresOpenaiAuth":false}}`, quota.PayPerUse, nil},
		{"other auth mode", initResponse + `{"id":2,"result":{"account":{"type":"synthetic"},"requiresOpenaiAuth":false}}`, quota.SourceUnsupported, nil},
		{"malformed account", initResponse + `{"id":2,"result":{"account":{"type":"chatgpt"}}}`, "", errMalformed},
		{"unsupported", initResponse + accountResponse + `{"id":3,"error":{"code":-32601,"message":"synthetic-secret"}}`, "", errUnsupported},
		{"offline or provider error", initResponse + accountResponse + `{"id":3,"error":{"code":-32603,"message":"synthetic-secret"}}`, "", errReadFailed},
		{"early EOF", initResponse + accountResponse, "", errReadFailed},
		{"bad json", initResponse + accountResponse + `{"id":3,`, "", errMalformed},
		{"wrong id", initResponse + accountResponse + `{"id":4,"result":{}}`, "", errMalformed},
		{"null result", initResponse + accountResponse + `{"id":3,"result":null}`, "", errMalformed},
		{"mixed envelope", initResponse + accountResponse + `{"id":3,"result":{},"error":{"code":-32601}}`, "", errMalformed},
		{"auth challenge", initResponse + `{"id":"server","method":"account/chatgptAuthTokens/refresh","params":{}}`, "", errReadFailed},
		{"oversized frame", strings.Repeat("x", maxFrame+1), "", errReadFailed},
		{"too many frames", strings.Repeat("{\"method\":\"notification\"}\n", maxFrames) + initResponse, "", errReadFailed},
		{"frame budget spans requests", strings.Repeat("{\"method\":\"notification\"}\n", maxFrames-2) + initResponse + accountResponse + `{"id":3,"result":{}}`, "", errReadFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			obs, err := readObservation(&sent, strings.NewReader(tc.transcript), func() time.Time { return sampledAt })
			if !errors.Is(err, tc.err) || obs.Reason != tc.reason || len(obs.Windows) != 0 ||
				strings.Contains(sent.String(), "synthetic-secret") {
				t.Fatalf("unexpected result: status=%q err=%v windows=%d", obs.Reason, err, len(obs.Windows))
			}
			if tc.reason != "" && strings.Contains(sent.String(), "account/rateLimits/read") {
				t.Fatal("read limits without a ChatGPT session")
			}
			if tc.name == "auth challenge" && strings.Count(sent.String(), "\n") != 3 {
				t.Fatal("sent a reply to the server's auth request")
			}
		})
	}
}

func TestObserveMissingAndCanceledExecutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	p, err := New(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := p.Observe(t.Context())
	if err != nil || obs.Reason != quota.Unavailable {
		t.Fatalf("missing CLI: reason=%q err=%v", obs.Reason, err)
	}

	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	obs, err = p.Observe(ctx)
	if !errors.Is(err, errReadFailed) || len(obs.Windows) != 0 ||
		!errors.Is(ctx.Err(), context.DeadlineExceeded) || time.Since(start) > 4*time.Second {
		t.Fatalf("child did not respect the deadline: reason=%q err=%v", obs.Reason, err)
	}
}

func TestObserveRunsNpmLauncherWithItsOwnNode(t *testing.T) {
	dir := t.TempDir()
	cli, node := filepath.Join(dir, "codex"), filepath.Join(dir, "node")
	if err := os.WriteFile(cli, []byte("#!/usr/bin/env node\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nread -r _\nprintf '%s' '" + initResponse + "'\nread -r _\nread -r _\n" +
		"printf '%s' '" + `{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}` + "\n'\n"
	if err := os.WriteFile(node, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p, err := New(cli, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := p.Observe(t.Context()); err != nil || obs.Reason != quota.NoSession {
		t.Fatalf("reason=%q err=%v", obs.Reason, err)
	}
}

func TestLiveCodexQuota(t *testing.T) {
	path := os.Getenv("AI_USAGE_BRIDGE_LIVE_CODEX")
	if path == "" {
		t.Skip("set AI_USAGE_BRIDGE_LIVE_CODEX to the approved CLI's absolute path for a native read")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal("could not locate login user's home")
	}
	p, err := New(path, home)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := p.Observe(t.Context())
	status := quota.Normalize(quota.Codex, quota.CodexAppServer, obs, err, time.Now())
	sanitized, err := json.Marshal(status)
	if err != nil {
		t.Fatal("could not encode quota status")
	}
	t.Log(string(sanitized))
	if status.Scope != quota.Subscription || status.Status != quota.Available && status.Status != quota.Limited {
		t.Fatal("the native read produced no usable subscription observation")
	}
}
