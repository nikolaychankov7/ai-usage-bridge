package claudeusage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/privatefs"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

func writeFakeClaude(t *testing.T, home string, now time.Time, signedIn bool) string {
	t.Helper()
	path := filepath.Join(home, "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	auth := `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"synthetic@example.invalid"}`
	if !signedIn {
		auth = `{"loggedIn":false}`
	}
	sessionReset := now.Add(time.Hour).Format(time.RFC3339)
	weeklyReset := now.Add(48 * time.Hour).Format(time.RFC3339)
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = auth ]; then
  printf '%%s\n' '%s'
  exit 0
fi
IFS= read -r line || exit 1
printf '%%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"init","response":{"claude_code_version":"test","commands":[{"name":"usage","builtin":true}],"account":{"email":"synthetic@example.invalid","apiProvider":"firstParty"}}}}'
IFS= read -r line || exit 1
printf '%%s\n' '{"type":"system","subtype":"init","tools":[],"mcp_servers":[],"apiKeySource":"none","claude_code_version":"test","plugins":[]}'
printf '%%s\n' '{"type":"assistant","message":{"model":"<synthetic>","role":"assistant","content":[]},"usage_report":{"rate_limits":{"limits":[{"kind":"session","percent":41,"resets_at":"%s"},{"kind":"weekly_all","percent":17,"resets_at":"%s"}]}}}'
printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":0,"duration_api_ms":0,"total_cost_usd":0,"modelUsage":{}}'
`, auth, sessionReset, weeklyReset)
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestProvider(t *testing.T, now time.Time, signedIn bool) (*Provider, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	exe := writeFakeClaude(t, home, now, signedIn)
	provider, err := New(Config{Executable: exe, ConfigDir: configDir}, state, home, "synthetic",
		func() time.Time { return now }, nil)
	if err != nil {
		t.Fatal(err)
	}
	return provider, state
}

func TestObserveReadsUsageWithoutStoringIdentity(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	provider, state := newTestProvider(t, now, true)
	obs, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if obs.Source != quota.ClaudeUsageReport || obs.Reason != "" || obs.Scope != quota.Subscription ||
		!obs.ObservedAt.Equal(now) || len(obs.Windows) != 2 {
		t.Fatalf("unexpected observation: %+v", obs)
	}
	status := quota.Normalize(quota.Claude, obs.Source, obs, nil, now)
	if status.Capability != quota.Native || status.Status != quota.Unknown {
		t.Fatalf("estimated reading should not be reported as usable: %+v", status)
	}
	byID := map[quota.WindowID]quota.Window{}
	for _, w := range status.Windows {
		byID[w.ID] = w
		if w.Evidence != quota.Estimated {
			t.Fatalf("expected estimated evidence: %+v", w)
		}
	}
	if got := *byID[quota.FiveHour].RemainingPercent; got != 59 {
		t.Fatalf("five-hour remaining: %v", got)
	}
	if got := *byID[quota.Weekly].RemainingPercent; got != 83 {
		t.Fatalf("weekly remaining: %v", got)
	}
	profile, _, _ := provider.profile()
	raw, err := os.ReadFile(filepath.Join(state, "claude-usage", "state-"+profile+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"synthetic", "example.invalid", "account", "organization"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("state persisted %q: %s", forbidden, raw)
		}
	}
}

func TestObserveReportsSignedOut(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	provider, _ := newTestProvider(t, now, false)
	obs, err := provider.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if obs.Reason != quota.NoSession {
		t.Fatalf("expected no_session, got %+v", obs)
	}
}

func TestSignInIsNoticedAfterRepeatedFailures(t *testing.T) {
	for _, refresh := range []bool{true, false} {
		start := time.Now().UTC().Truncate(time.Second)
		p, _ := newTestProvider(t, start, false)
		now := start
		p.now = func() time.Time { return now }
		for range 4 {
			if _, err := p.Observe(t.Context()); err != nil {
				t.Fatal(err)
			}
			now = now.Add(Interval)
		}
		last := now.Add(-Interval)
		writeFakeClaude(t, p.home, now, true)
		p.config.Refresh = refresh
		if refresh {
			now = last.Add(refreshGap)
		}
		if obs, err := p.Observe(t.Context()); err != nil || !obs.ObservedAt.Equal(now) {
			t.Fatalf("refresh %v: sign-in was not noticed: %+v, %v", refresh, obs, err)
		}
	}
}

func TestPayPerUseSignInRecoversWithSubscription(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, start, true)
	now := start
	p.now = func() time.Time { return now }
	subscribed, err := os.ReadFile(p.config.Executable)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"api_key", "api_key_helper", "third_party"} {
		script := "#!/bin/sh\necho '{\"loggedIn\":true,\"authMethod\":\"" + method + "\",\"apiProvider\":\"firstParty\"}'\n"
		if err := os.WriteFile(p.config.Executable, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		if obs, err := p.Observe(t.Context()); err != nil || obs.Reason != quota.PayPerUse {
			t.Fatalf("%s: got %+v, %v", method, obs, err)
		}
		now = now.Add(Interval)
	}
	if err := os.WriteFile(p.config.Executable, subscribed, 0700); err != nil {
		t.Fatal(err)
	}
	if obs, err := p.Observe(t.Context()); err != nil || !obs.ObservedAt.Equal(now) {
		t.Fatalf("subscription was not noticed: %+v, %v", obs, err)
	}
}

func TestEarlierSubscriptionStopIsRetried(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, now, true)
	if _, err := p.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}
	profile, _, _ := p.profile()
	old := fmt.Sprintf(`{"version":1,"attempted_at":%q,"stopped":"not_a_subscription_sign_in"}`, now.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(p.dir, "state-"+profile+".json"), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if obs, err := p.Observe(t.Context()); err != nil || !obs.ObservedAt.Equal(now) {
		t.Fatalf("old stop was kept: %+v, %v", obs, err)
	}
}

func TestObserveReadsOnlyWhenDue(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	provider, _ := newTestProvider(t, now, true)
	if _, err := provider.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := provider.Status().Health
	if first != "ok" {
		t.Fatalf("expected ok health, got %q", first)
	}
	// A second call inside Interval serves the saved reading without running the CLI.
	if err := os.Chmod(provider.config.Executable, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(provider.config.Executable, 0700)
	obs, err := provider.Observe(t.Context())
	if err != nil || obs.Reason != "" {
		t.Fatalf("cached observation failed: %+v %v", obs, err)
	}
}

func TestManualRefreshRespectsGapAndFailureBackoff(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, start, true)
	now := start
	p.now = func() time.Time { return now }
	observe := func() quota.Observation {
		t.Helper()
		obs, err := p.Observe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return obs
	}
	observe()
	p.config.Refresh = true
	now = start.Add(30 * time.Second)
	if obs := observe(); !obs.ObservedAt.Equal(start) {
		t.Fatal("manual refresh bypassed minimum gap")
	}
	if p.Status().Refresh != RefreshQueued {
		t.Fatal("manual refresh did not report a queued request")
	}
	p.config.Refresh = false
	now = start.Add(refreshGap)
	if obs := observe(); !obs.ObservedAt.Equal(now) {
		t.Fatal("pending refresh did not run at the minimum gap")
	}
	if err := os.Chmod(p.config.Executable, 0000); err != nil {
		t.Fatal(err)
	}
	now = start.Add(2 * refreshGap)
	p.config.Refresh = true
	observe()
	if err := os.Chmod(p.config.Executable, 0700); err != nil {
		t.Fatal(err)
	}
	now = now.Add(refreshGap)
	if obs := observe(); !obs.ObservedAt.IsZero() {
		t.Fatal("manual refresh bypassed failure backoff")
	}
}

func TestManualRefreshSurvivesLockContention(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, start, true)
	now := start
	p.now = func() time.Time { return now }
	if _, err := p.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}

	lock, err := privatefs.Open(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	now = start.Add(2 * refreshGap)
	p.config.Refresh = true
	_, observeErr := p.Observe(t.Context())
	lock.Close()
	if observeErr == nil || p.Status().Refresh != RefreshQueued {
		t.Fatalf("contended refresh was not queued: %+v, %v", p.Status(), observeErr)
	}

	p.config.Refresh = false
	obs, err := p.Observe(t.Context())
	if err != nil || !obs.ObservedAt.Equal(now) {
		t.Fatalf("next automatic poll did not run the queued request: %+v, %v", obs, err)
	}
	profile, _, _ := p.profile()
	if _, err := os.Stat(filepath.Join(p.dir, "refresh-"+profile)); !os.IsNotExist(err) {
		t.Fatalf("processed request was not consumed: %v", err)
	}
}

func TestProfileChangeDoesNotReuseAnotherProfilesReadings(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, now, true)
	originalConfig := p.config
	if _, err := p.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()
	p.config.ConfigDir = otherDir
	p.config.Executable = writeFakeClaude(t, otherDir, now, false)
	obs, err := p.Observe(t.Context())
	if err != nil || obs.Reason != quota.NoSession || len(p.Status().Last.Windows) != 0 {
		t.Fatalf("signed-out profile saw another profile's reading: %+v, %v", obs, err)
	}
	p.config = originalConfig
	obs, err = p.Observe(t.Context())
	if err != nil || !obs.ObservedAt.Equal(now) {
		t.Fatalf("switching back did not restore the original profile's reading: %+v, %v", obs, err)
	}
}

func TestDefaultProfileOmitsConfigOverrideAndHasSeparateState(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	p, _ := newTestProvider(t, now, true)
	exe := p.config.Executable
	fake, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate different credentials for the exact same directory when it is
	// explicitly selected. Fail closed if usage is attempted with the override.
	script := `#!/bin/sh
if [ "${CLAUDE_CONFIG_DIR+x}" = x ]; then
  if [ "$1" = auth ]; then printf '%s\n' '{"loggedIn":false}'; fi
  exit 1
fi
` + string(fake)
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	explicitConfig := p.config
	obs, err := p.Observe(t.Context())
	if err != nil || obs.Reason != quota.NoSession {
		t.Fatalf("explicit profile: %+v, %v", obs, err)
	}
	p.config.ConfigDir = ""
	p.config.Refresh = true
	obs, err = p.Observe(t.Context())
	if err != nil || len(obs.Windows) != 2 || p.Status().Refresh != RefreshUpdated {
		t.Fatalf("default profile inherited an override or backoff: %+v, %+v, %v", obs, p.Status(), err)
	}
	p.config = explicitConfig
	obs, err = p.Observe(t.Context())
	if err != nil || obs.Reason != quota.NoSession || len(p.Status().Last.Windows) != 0 {
		t.Fatalf("explicit profile received the default profile's reading: %+v, %+v, %v", obs, p.Status(), err)
	}
}

func TestLegacySafetyStopIsKeptWithoutImportingItsSample(t *testing.T) {
	p, _ := newTestProvider(t, time.Now(), true)
	if err := os.Mkdir(p.dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"version":1,"stopped":"unexpected_inference","sample":{"observed_at":"2026-01-02T03:04:05Z","five_hour":{"used_percent":10},"weekly":{"used_percent":20}}}`)
	if err := os.WriteFile(filepath.Join(p.dir, "state.json"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	p.config.Refresh = true
	obs, err := p.Observe(t.Context())
	if err != nil || obs.Reason != quota.Unavailable || p.Status().Refresh != RefreshUnavailable ||
		p.Status().Health != "stopped (unexpected_inference)" || len(p.Status().Last.Windows) != 0 {
		t.Fatalf("legacy safety stop or profile scope was lost: %+v, %v", p.Status(), err)
	}
}

func TestDefaultProfileKeepsPreviousSafetyStop(t *testing.T) {
	p, _ := newTestProvider(t, time.Now(), true)
	p.config.ConfigDir = ""
	_, _, previousStateName := p.profile()
	if err := os.Mkdir(p.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, previousStateName), []byte(`{"version":1,"stopped":"unexpected_inference"}`), 0600); err != nil {
		t.Fatal(err)
	}
	obs, err := p.Observe(t.Context())
	if err != nil || len(obs.Windows) != 0 || p.Status().Health != "stopped (unexpected_inference)" {
		t.Fatalf("default profile ignored the previous reader's guard: %+v, %+v, %v", obs, p.Status(), err)
	}
}
