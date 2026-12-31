// Command ai-usage-bridge-helper collects local subscription quota from the
// installed Codex, Claude Code and Antigravity CLIs and prints one snapshot as
// JSON. It reads no credentials, stores no account identity and makes no
// requests except through the providers' own local CLIs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/agyquota"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/claudeusage"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/codexquota"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/privatefs"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const collectTimeout = 40 * time.Second

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "ai-usage-bridge-helper:", err)
		os.Exit(1)
	}
}

func run(args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("ai-usage-bridge-helper", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	refreshClaude := flags.Bool("refresh-claude", false, "request an early Claude usage read")
	homeFlag := flags.String("home", "", "override the home directory")
	stateFlag := flags.String("state-dir", "", "override the state directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	home := *homeFlag
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return errors.New("could not locate the current user's home directory")
		}
	}
	if !filepath.IsAbs(home) {
		return errors.New("home directory must be absolute")
	}
	home = filepath.Clean(home)
	dir := *stateFlag
	if dir == "" {
		dir = os.Getenv("AI_USAGE_BRIDGE_STATE_DIR")
	}
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil || !filepath.IsAbs(base) {
			return errors.New("could not locate the user's configuration directory")
		}
		dir = filepath.Join(base, "AIUsageBridge")
	}
	if !filepath.IsAbs(dir) {
		return errors.New("state directory must be absolute")
	}
	dir = filepath.Clean(dir)
	if err := ensureStateDir(dir); err != nil {
		return err
	}
	providers := detectProviders(home, dir, os.Getenv("USER"), *refreshClaude, diagnostics)
	statuses, now := collect(context.Background(), providers)
	var claude claudeusage.Status
	if p, ok := providers[quota.Claude].(*claudeusage.Provider); ok {
		claude = p.Status()
	} else {
		if detectExecutable("claude", "AI_USAGE_BRIDGE_CLAUDE", home) != "" {
			claude.Health = "configuration not usable"
		}
		if *refreshClaude {
			claude.Refresh = claudeusage.RefreshUnavailable
		}
	}
	// Lock only the cache transaction; provider calls don't hold this lock.
	store, err := privatefs.Open(dir)
	if err != nil {
		fmt.Fprintln(diagnostics, "ai-usage-bridge-helper: quota snapshot cache unavailable")
		return json.NewEncoder(out).Encode(newQuotaSnapshot(now, statuses, claude, nil))
	}
	defer store.Close()
	snapshot := newQuotaSnapshot(now, statuses, claude, loadLastReadings(store, now))
	if err := store.SaveAs(quotaSnapshotName, "quota-snapshot.next", snapshot); err != nil {
		fmt.Fprintln(diagnostics, "ai-usage-bridge-helper: could not save quota snapshot")
	}
	return json.NewEncoder(out).Encode(snapshot)
}

func detectProviders(home, stateDir, userName string, refreshClaude bool, diagnostics io.Writer) map[quota.ProviderID]quota.Provider {
	if userName == "" || strings.ContainsAny(userName, "/\x00") {
		if u, err := user.Current(); err == nil && !strings.ContainsAny(u.Username, "/\x00") {
			userName = u.Username
		} else {
			userName = "user"
		}
	}
	providers := map[quota.ProviderID]quota.Provider{}
	if path := detectExecutable("codex", "AI_USAGE_BRIDGE_CODEX", home); path != "" {
		if provider, err := codexquota.New(path, home); err == nil {
			providers[quota.Codex] = provider
		}
	}
	if path := detectExecutable("claude", "AI_USAGE_BRIDGE_CLAUDE", home); path != "" {
		if provider, err := claudeusage.New(claudeusage.Config{Executable: path, ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"), Refresh: refreshClaude},
			stateDir, home, userName, time.Now, diagnostics); err == nil {
			providers[quota.Claude] = provider
		}
	}
	if path := detectExecutable("agy", "AI_USAGE_BRIDGE_AGY", home); path != "" {
		if provider, err := agyquota.New(path, home); err == nil {
			providers[quota.Antigravity] = provider
		}
	}
	return providers
}

func collect(parent context.Context, providers map[quota.ProviderID]quota.Provider) ([]quota.ProviderStatus, time.Time) {
	ctx, cancel := context.WithTimeout(parent, collectTimeout)
	defer cancel()
	ids := []quota.ProviderID{quota.Codex, quota.Claude, quota.Antigravity}
	type result struct {
		observation quota.Observation
		err         error
	}
	results := make([]result, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		provider := providers[id]
		if provider == nil {
			results[i].observation.Reason = quota.Unavailable
			continue
		}
		wg.Go(func() {
			results[i].observation, results[i].err = provider.Observe(ctx)
		})
	}
	wg.Wait()
	// A fast provider can cross a reset while waiting for a slower one.
	now := time.Now().UTC()
	statuses := make([]quota.ProviderStatus, len(ids))
	for i, result := range results {
		id, source := ids[i], result.observation.Source
		if source == "" {
			source = quota.NativeSource(id)
		}
		statuses[i] = quota.Normalize(id, source, result.observation, result.err, now)
	}
	return statuses, now
}

func ensureStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return errors.New("could not create state directory")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("state directory must be a real directory with mode 0700")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errors.New("state directory must belong to the current user")
	}
	return nil
}
