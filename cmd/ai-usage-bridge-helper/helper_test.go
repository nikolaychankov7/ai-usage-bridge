package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/claudeusage"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/privatefs"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

func TestDetectExecutableOverrideAndMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TEST_HELPER_CLI", filepath.Join(home, "missing"))
	if got := detectExecutable("codex", "TEST_HELPER_CLI", home); got != "" {
		t.Fatalf("missing override was accepted: %q", got)
	}
	exe := filepath.Join(home, "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(exe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_HELPER_CLI", exe)
	if got := detectExecutable("codex", "TEST_HELPER_CLI", home); got != exe {
		t.Fatalf("override: got %q, want %q", got, exe)
	}
}

func TestLatestClaudeVersionUsesNumericOrder(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "share", "claude", "versions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"2.1.9", "2.1.100", "unrelated"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if want, got := filepath.Join(dir, "2.1.100"), latestClaudeVersion(home); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDetectCLIInNodeManagers(t *testing.T) {
	for _, pattern := range []string{
		".nvm/versions/node/v*/bin",
		".local/share/fnm/node-versions/v*/installation/bin",
		"Library/Application Support/fnm/node-versions/v*/installation/bin",
		".asdf/installs/nodejs/*/bin",
		".local/share/mise/installs/node/*/bin",
	} {
		home := t.TempDir()
		var want string
		for _, version := range []string{"9.1.0", "22.2.0"} {
			want = filepath.Join(home, strings.Replace(pattern, "*", version, 1), "codex")
			if err := os.MkdirAll(filepath.Dir(want), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(want, nil, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if got := nodeManagerCLI(home, "codex"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestCodexPrefersDirectInstallToNodeManager(t *testing.T) {
	home := t.TempDir()
	direct := filepath.Join(home, ".cargo", "bin", "codex")
	for _, path := range []string{direct, filepath.Join(home, ".nvm", "versions", "node", "v22.2.0", "bin", "codex")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TEST_HELPER_CLI", "")
	if got := detectExecutable("codex", "TEST_HELPER_CLI", home); got != direct {
		t.Fatalf("got %q, want %q", got, direct)
	}
}

func TestRunReportsUnusableClaudeConfiguration(t *testing.T) {
	home := t.TempDir()
	exe := filepath.Join(home, "claude")
	if err := os.WriteFile(exe, nil, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AI_USAGE_BRIDGE_CLAUDE", exe)
	t.Setenv("AI_USAGE_BRIDGE_CODEX", "/nonexistent")
	t.Setenv("AI_USAGE_BRIDGE_AGY", "/nonexistent")
	t.Setenv("CLAUDE_CONFIG_DIR", home+"/profile/")
	var out bytes.Buffer
	if err := run([]string{"--home", home, "--state-dir", filepath.Join(home, "state")}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"claude_reader":"configuration not usable"`) {
		t.Fatalf("configuration error was not reported: %s", out.String())
	}
}

func TestDetectClaudeInNodeManager(t *testing.T) {
	for _, path := range []string{"/opt/homebrew/bin/claude", "/usr/local/bin/claude", "/usr/bin/claude"} {
		if isExecutable(path) {
			t.Skip("a system-wide claude takes precedence")
		}
	}
	home := t.TempDir()
	want := filepath.Join(home, ".nvm", "versions", "node", "v22.2.0", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(want), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("TEST_HELPER_CLI", "")
	if got := detectExecutable("claude", "TEST_HELPER_CLI", home); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestClaudePrefersLocalInstallationToPath(t *testing.T) {
	home, pathDir := t.TempDir(), t.TempDir()
	local := filepath.Join(home, ".local", "bin", "claude")
	wrapper := filepath.Join(pathDir, "claude")
	if err := os.MkdirAll(filepath.Dir(local), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{local, wrapper} {
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", pathDir)
	t.Setenv("AI_USAGE_BRIDGE_CLAUDE", "")
	if got := detectExecutable("claude", "AI_USAGE_BRIDGE_CLAUDE", home); got != local {
		t.Fatalf("local install: got %q, want %q", got, local)
	}
	t.Setenv("AI_USAGE_BRIDGE_CLAUDE", wrapper)
	if got := detectExecutable("claude", "AI_USAGE_BRIDGE_CLAUDE", home); got != wrapper {
		t.Fatalf("explicit override: got %q, want %q", got, wrapper)
	}
}

func TestRunOutputsSnapshotAndPersistsLastReadings(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	agy := filepath.Join(home, "agy")
	reset := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	script := `#!/bin/sh
printf '%s\n' '{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.43,"reset_time":"` + reset + `"},{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.70}]}]}}}'
`
	if err := os.WriteFile(agy, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AI_USAGE_BRIDGE_AGY", agy)
	t.Setenv("AI_USAGE_BRIDGE_CODEX", filepath.Join(root, "missing"))
	t.Setenv("AI_USAGE_BRIDGE_CLAUDE", filepath.Join(root, "missing"))

	var out, diagnostics bytes.Buffer
	if err := run([]string{"--home", home, "--state-dir", state}, &out, &diagnostics); err != nil {
		t.Fatalf("run failed: %v (stderr: %s)", err, diagnostics.String())
	}
	var snap quotaSnapshot
	if err := json.Unmarshal(out.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Version != quotaSnapshotVersion || len(snap.Providers) != 3 || snap.WrittenAt.IsZero() {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	byID := map[quota.ProviderID]snapshotProvider{}
	for _, p := range snap.Providers {
		byID[p.Provider] = p
	}
	if got := byID[quota.Antigravity].Status; got != quota.Available {
		t.Fatalf("Antigravity status: %s", got)
	}
	if got := byID[quota.Codex].Reason; got != quota.Unavailable {
		t.Fatalf("Codex reason: %s", got)
	}
	if got := byID[quota.Claude].Reason; got != quota.Unavailable {
		t.Fatalf("Claude reason: %s", got)
	}
	info, err := os.Stat(filepath.Join(state, quotaSnapshotName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("snapshot mode: %v", info.Mode().Perm())
	}
}

func TestSnapshotCarriesLastReadingWhenWindowIsStale(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	seen := now.Add(-5 * time.Minute)
	remaining := 72.0
	last := map[lastKey]lastReading{}
	statuses := []quota.ProviderStatus{{
		Provider: quota.Codex, Status: quota.Unknown, Capability: quota.Native,
		Source: quota.CodexAppServer, Reason: quota.NoSession,
	}}
	snap := newQuotaSnapshot(now, statuses, claudeusage.Status{}, last)
	if len(snap.Providers) != 1 || len(snap.Providers[0].Windows) != 0 {
		t.Fatalf("unexpected first snapshot: %+v", snap)
	}
	last[lastKey{quota.Codex, quota.Primary}] = lastReading{Remaining: remaining, ObservedAt: seen, Duration: 18000}
	snap = newQuotaSnapshot(now, statuses, claudeusage.Status{}, last)
	p := snap.Providers[0]
	if len(p.Windows) != 1 || p.Windows[0].Status != quota.Stale ||
		p.Windows[0].LastRemainingPercent == nil || *p.Windows[0].LastRemainingPercent != remaining ||
		p.Windows[0].LastObservedAt == nil || !p.Windows[0].LastObservedAt.Equal(seen) {
		t.Fatalf("last reading was not carried: %+v", p.Windows)
	}
	dir := t.TempDir()
	store, err := privatefs.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveAs(quotaSnapshotName, "quota-snapshot.next", snap); err != nil {
		t.Fatal(err)
	}
	loaded := loadLastReadings(store, now)
	got, ok := loaded[lastKey{quota.Codex, quota.Primary}]
	if !ok || got.Remaining != remaining || !got.ObservedAt.Equal(seen) || got.Duration != 18000 {
		t.Fatalf("last reading did not round-trip: %+v", loaded)
	}
}

func TestSnapshotNeverUsesUnscopedClaudeHistory(t *testing.T) {
	now := time.Now().UTC()
	seen := now.Add(-time.Hour)
	statuses := []quota.ProviderStatus{{Provider: quota.Claude, Reason: quota.NoSession, Capability: quota.Native}}
	shared := map[lastKey]lastReading{
		{quota.Claude, quota.FiveHour}: {Remaining: 3, ObservedAt: seen},
	}
	snap := newQuotaSnapshot(now, statuses, claudeusage.Status{}, shared)
	if len(snap.Providers[0].Windows) != 0 {
		t.Fatal("a reading from the shared snapshot leaked into Claude's profile")
	}
	used := 25.0
	claude := claudeusage.Status{Last: quota.Observation{
		Scope: quota.Subscription, ObservedAt: seen, MaxAge: time.Minute,
		Windows: []quota.WindowObservation{{ID: quota.FiveHour, UsedPercent: &used, Evidence: quota.Estimated}},
	}}
	snap = newQuotaSnapshot(now, statuses, claude, shared)
	windows := snap.Providers[0].Windows
	if len(windows) != 1 || windows[0].LastRemainingPercent == nil || *windows[0].LastRemainingPercent != 75 ||
		windows[0].Status != quota.Stale {
		t.Fatalf("scoped Claude fallback was not preserved: %+v", windows)
	}
}
