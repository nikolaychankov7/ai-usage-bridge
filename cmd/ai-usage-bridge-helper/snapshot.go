package main

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/claudeusage"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/privatefs"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const (
	quotaSnapshotName    = "quota-snapshot.json"
	quotaSnapshotVersion = 1
	maxQuotaSnapshotSize = 64 * 1024
)

type snapshotWindow struct {
	quota.Window
	LastRemainingPercent *float64   `json:"last_remaining_percent,omitempty"`
	LastObservedAt       *time.Time `json:"last_observed_at,omitempty"`
}

type snapshotProvider struct {
	quota.ProviderStatus
	Windows []snapshotWindow `json:"windows,omitempty"`
}

type lastReading struct {
	Remaining  float64
	ObservedAt time.Time
	Duration   int64
	ResetAt    *time.Time
}

type lastKey struct {
	Provider quota.ProviderID
	Window   quota.WindowID
}

type quotaSnapshot struct {
	Version       int                       `json:"version"`
	WrittenAt     time.Time                 `json:"written_at"`
	Providers     []snapshotProvider        `json:"providers"`
	ClaudeReader  string                    `json:"claude_reader,omitempty"`
	ClaudeRefresh claudeusage.RefreshResult `json:"claude_refresh,omitempty"`
}

func newQuotaSnapshot(at time.Time, statuses []quota.ProviderStatus, claude claudeusage.Status, last map[lastKey]lastReading) quotaSnapshot {
	out := quotaSnapshot{
		Version: quotaSnapshotVersion, WrittenAt: at.UTC(), Providers: []snapshotProvider{},
		ClaudeReader: claude.Health, ClaudeRefresh: claude.Refresh,
	}
	for _, status := range statuses {
		if status.Provider != quota.Codex && status.Provider != quota.Claude && status.Provider != quota.Antigravity {
			continue
		}
		provider := snapshotProvider{ProviderStatus: status}
		history := last
		if status.Provider == quota.Claude {
			// Only the Claude reader knows which profile owns its last sample.
			history = claudeHistory(claude.Last, at)
		}
		for _, w := range status.Windows {
			key := lastKey{status.Provider, w.ID}
			entry := snapshotWindow{Window: w}
			if old, ok := history[key]; ok && (w.RemainingPercent == nil || status.ObservedAt == nil || old.ObservedAt.After(*status.ObservedAt)) {
				value, seen := old.Remaining, old.ObservedAt
				entry.LastRemainingPercent, entry.LastObservedAt = &value, &seen
				if w.DurationSeconds == 0 {
					entry.DurationSeconds = old.Duration
				}
			}
			provider.Windows = append(provider.Windows, entry)
		}
		for key, old := range history {
			if key.Provider != status.Provider ||
				slices.ContainsFunc(status.Windows, func(w quota.Window) bool { return w.ID == key.Window }) {
				continue
			}
			value, seen := old.Remaining, old.ObservedAt
			provider.Windows = append(provider.Windows, snapshotWindow{
				Window:               quota.Window{ID: key.Window, Status: quota.Stale, DurationSeconds: old.Duration, ResetAt: old.ResetAt},
				LastRemainingPercent: &value, LastObservedAt: &seen,
			})
		}
		slices.SortFunc(provider.Windows, func(a, b snapshotWindow) int {
			switch {
			case a.ID < b.ID:
				return -1
			case a.ID > b.ID:
				return 1
			}
			return 0
		})
		out.Providers = append(out.Providers, provider)
	}
	return out
}

func claudeHistory(obs quota.Observation, now time.Time) map[lastKey]lastReading {
	if obs.ObservedAt.IsZero() || obs.ObservedAt.After(now) {
		return nil
	}
	// Normalize at collection time to recover the percentage for gray display,
	// even if this window has since expired.
	status := quota.Normalize(quota.Claude, quota.ClaudeUsageReport, obs, nil, obs.ObservedAt)
	history := make(map[lastKey]lastReading, len(status.Windows))
	for _, w := range status.Windows {
		if w.RemainingPercent != nil {
			history[lastKey{quota.Claude, w.ID}] = lastReading{*w.RemainingPercent, obs.ObservedAt.UTC(), w.DurationSeconds, w.ResetAt}
		}
	}
	return history
}

func loadLastReadings(store *privatefs.Store, now time.Time) map[lastKey]lastReading {
	raw, err := store.Read(quotaSnapshotName, maxQuotaSnapshotSize)
	if err != nil {
		return nil
	}
	var old quotaSnapshot
	if json.Unmarshal(raw, &old) != nil || old.Version != quotaSnapshotVersion {
		return nil
	}
	last := map[lastKey]lastReading{}
	for _, p := range old.Providers {
		for _, w := range p.Windows {
			if !cacheWindow(p.Provider, w.ID) || w.DurationSeconds < 0 {
				continue
			}
			value, seen := w.RemainingPercent, p.ObservedAt
			if value == nil || seen == nil || w.LastObservedAt != nil && w.LastObservedAt.After(*seen) {
				value, seen = w.LastRemainingPercent, w.LastObservedAt
			}
			if value == nil || seen == nil || *value < 0 || *value > 100 || seen.IsZero() || seen.After(now.Add(5*time.Second)) {
				continue
			}
			key := lastKey{p.Provider, w.ID}
			if prev, ok := last[key]; !ok || seen.After(prev.ObservedAt) {
				last[key] = lastReading{*value, seen.UTC(), w.DurationSeconds, w.ResetAt}
			}
		}
	}
	return last
}

func cacheWindow(provider quota.ProviderID, id quota.WindowID) bool {
	switch provider {
	case quota.Codex:
		return id == quota.Primary || id == quota.Secondary
	case quota.Antigravity:
		return id == quota.FiveHour || id == quota.Weekly || id == quota.ThirdPartyFiveHour || id == quota.ThirdPartyWeekly
	}
	return false
}
