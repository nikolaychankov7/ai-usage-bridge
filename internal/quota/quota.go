// Package quota defines the redacted quota boundary shared by the provider
// adapters and the snapshot helper.
package quota

import (
	"context"
	"math"
	"slices"
	"time"
)

type ProviderID string

const (
	Codex       ProviderID = "Codex"
	Claude      ProviderID = "Claude Code"
	Antigravity ProviderID = "Antigravity"
)

type Capability string

const (
	Unsupported Capability = "unsupported_in_this_release"
	Native      Capability = "native"
)

type Source string

const (
	CodexAppServer Source = "codex_app_server"
	// ClaudeUsageReport is the report of the CLI's built-in /usage command.
	ClaudeUsageReport Source = "claude_usage_report"
	// AgyUsage is the output of the Antigravity CLI `agy usage --json` command.
	AgyUsage Source = "agy_usage"
)

// NativeSource returns the default source mapping for a provider.
func NativeSource(id ProviderID) Source {
	switch id {
	case Codex:
		return CodexAppServer
	case Claude:
		return ClaudeUsageReport
	case Antigravity:
		return AgyUsage
	default:
		return ""
	}
}

// native reports whether source is a default mapping for the provider.
func native(id ProviderID, source Source) bool {
	return source != "" && source == NativeSource(id)
}

type Status string

const (
	Unknown   Status = "unknown"
	Available Status = "available"
	Limited   Status = "limited"
	Stale     Status = "stale"
	Error     Status = "error"
)

type Reason string

const (
	NoObservation     Reason = "no_observation"
	NoSession         Reason = "no_session"
	Unavailable       Reason = "unavailable"
	SourceUnsupported Reason = "source_unsupported"
	// PayPerUse means the sign-in is billed by usage, so no quota exists.
	PayPerUse  Reason = "pay_per_use"
	ReadFailed Reason = "read_failed"
	Malformed  Reason = "malformed"
)

type AccountScope string

const (
	ScopeUnknown AccountScope = "unknown"
	Subscription AccountScope = "subscription"
)

type WindowID string

const (
	Primary            WindowID = "primary"
	Secondary          WindowID = "secondary"
	FiveHour           WindowID = "five_hour"
	Weekly             WindowID = "weekly"
	ThirdPartyFiveHour WindowID = "third_party_five_hour"
	ThirdPartyWeekly   WindowID = "third_party_weekly"
)

type Evidence string

const (
	Reported  Evidence = "reported"
	Estimated Evidence = "estimated"
)

// Provider reads existing quota data, either saved locally or reported by the
// provider's own CLI. Implementations must honor cancellation and bound I/O,
// and must never invoke inference or spend credits. An expected absence uses
// Reason. Errors are reduced to a fixed public code.
type Provider interface {
	Observe(context.Context) (Observation, error)
}

// Observation holds adapter-mapped usage only. ObservedAt is the time the
// source actually reported this sample, including when reading a cached sample.
type Observation struct {
	// Source names the mapping used when a provider has more than one. Empty
	// means the provider's default.
	Source     Source
	Scope      AccountScope
	ObservedAt time.Time
	MaxAge     time.Duration
	Reason     Reason
	Windows    []WindowObservation
}

type WindowObservation struct {
	ID WindowID
	// ObservedAt dates a window sampled before the rest of its observation,
	// so it expires on its own. Zero means the observation's time.
	ObservedAt                    time.Time
	DurationSeconds               int64     // Zero means unknown.
	ResetAt                       time.Time // Zero means unknown.
	UsedPercent, RemainingPercent *float64
	Evidence                      Evidence
}

// ProviderStatus includes only bounded identities and sanitized observations.
type ProviderStatus struct {
	Provider   ProviderID   `json:"provider"`
	Status     Status       `json:"status"`
	Capability Capability   `json:"capability"`
	Source     Source       `json:"source,omitempty"`
	Scope      AccountScope `json:"account_scope,omitempty"`
	Reason     Reason       `json:"reason,omitempty"`
	ObservedAt *time.Time   `json:"observed_at,omitempty"`
	FreshUntil *time.Time   `json:"fresh_until,omitempty"`
	Windows    []Window     `json:"windows,omitempty"`
}

type Window struct {
	ID               WindowID   `json:"id"`
	Status           Status     `json:"status"`
	Reason           Reason     `json:"reason,omitempty"`
	DurationSeconds  int64      `json:"duration_seconds,omitempty"`
	ResetAt          *time.Time `json:"reset_at,omitempty"`
	FreshUntil       *time.Time `json:"fresh_until,omitempty"`
	UsedPercent      *float64   `json:"used_percent,omitempty"`
	RemainingPercent *float64   `json:"remaining_percent,omitempty"`
	Evidence         Evidence   `json:"evidence,omitempty"`
}

// Normalize evaluates an observation at an explicit clock instant. Quota
// expires at the earlier of the source freshness deadline and a known reset.
func Normalize(id ProviderID, source Source, obs Observation, readErr error, now time.Time) ProviderStatus {
	p := ProviderStatus{Provider: id, Status: Unknown, Capability: Unsupported}
	switch id {
	case Codex, Claude, Antigravity:
	default:
		p.Provider = ""
		return p
	}
	if !native(id, source) {
		return p
	}
	p.Capability = Native
	p.Source, p.Scope = source, ScopeUnknown
	if readErr != nil {
		p.Status, p.Reason = Error, ReadFailed
		return p
	}
	switch obs.Reason {
	case "":
	case NoObservation, NoSession, Unavailable, PayPerUse:
		p.Reason = obs.Reason
		return p
	case SourceUnsupported:
		p.Capability, p.Reason = Unsupported, SourceUnsupported
		return p
	default:
		p.Status, p.Reason = Error, Malformed
		return p
	}
	if len(obs.Windows) == 0 {
		p.Reason = NoObservation
		return p
	}
	if len(obs.Windows) > 4 || (obs.Scope != "" && obs.Scope != ScopeUnknown && obs.Scope != Subscription) {
		p.Status, p.Reason = Error, Malformed
		return p
	}
	if obs.ObservedAt.IsZero() {
		p.Reason = NoObservation
		return p
	}
	observed := obs.ObservedAt.UTC()
	deadline := observed.Add(obs.MaxAge)
	if !validTime(observed) || observed.After(now) || obs.MaxAge <= 0 || !validTime(deadline) {
		p.Status, p.Reason = Error, Malformed
		return p
	}
	seen := make(map[WindowID]bool, len(obs.Windows))
	for _, w := range obs.Windows {
		switch w.ID {
		case Primary, Secondary, FiveHour, Weekly, ThirdPartyFiveHour, ThirdPartyWeekly:
		default:
			p.Status, p.Reason = Error, Malformed
			return p
		}
		if seen[w.ID] {
			p.Status, p.Reason = Error, Malformed
			return p
		}
		seen[w.ID] = true
	}

	if obs.Scope != "" {
		p.Scope = obs.Scope
	}
	p.ObservedAt, p.FreshUntil = &observed, &deadline
	for _, w := range obs.Windows {
		normalized := normalizeWindow(w, observed, obs.MaxAge, now)
		p.Windows = append(p.Windows, normalized)
		if statusRank(normalized.Status) > statusRank(p.Status) {
			p.Status = normalized.Status
		}
	}
	slices.SortFunc(p.Windows, func(a, b Window) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return p
}

func normalizeWindow(w WindowObservation, observed time.Time, maxAge time.Duration, now time.Time) Window {
	out := Window{ID: w.ID, Status: Unknown}
	// A window can only be older than its observation.
	badTime := false
	if at := w.ObservedAt.UTC(); !w.ObservedAt.IsZero() {
		badTime = !validTime(at) || at.After(observed)
		observed = at
	}
	deadline := observed.Add(maxAge)
	if badTime || w.DurationSeconds < 0 ||
		(!w.ResetAt.IsZero() && !validTime(w.ResetAt.UTC())) ||
		(w.Evidence != "" && w.Evidence != Reported && w.Evidence != Estimated) ||
		!validPercent(w.UsedPercent) || !validPercent(w.RemainingPercent) ||
		(w.UsedPercent != nil && w.RemainingPercent != nil && math.Abs(*w.UsedPercent+*w.RemainingPercent-100) > 1e-9) {
		out.Status, out.Reason = Error, Malformed
		return out
	}
	out.DurationSeconds = w.DurationSeconds
	if !w.ResetAt.IsZero() {
		reset := w.ResetAt.UTC()
		out.ResetAt = &reset
		if reset.Before(deadline) {
			deadline = reset
		}
	}
	out.FreshUntil = &deadline
	if !now.Before(deadline) {
		out.Status = Stale
		return out
	}
	if w.UsedPercent == nil && w.RemainingPercent == nil || w.Evidence == "" {
		out.Reason = NoObservation
		return out
	}
	var used, remaining float64
	if w.UsedPercent != nil {
		used = *w.UsedPercent
		remaining = 100 - used
	}
	if w.RemainingPercent != nil {
		remaining = *w.RemainingPercent
		if w.UsedPercent == nil {
			used = 100 - remaining
		}
	}
	out.UsedPercent, out.RemainingPercent, out.Evidence = &used, &remaining, w.Evidence
	if w.Evidence == Reported {
		out.Status = Available
		if remaining == 0 {
			out.Status = Limited
		}
	}
	return out
}

func validTime(t time.Time) bool { return t.Year() >= 1 && t.Year() <= 9999 }

func validPercent(value *float64) bool {
	return value == nil || (*value >= 0 && *value <= 100)
}

// A confirmed exhausted window is actionable even when another window is
// missing. Inspect individual windows for partial or mixed observations.
func statusRank(status Status) int {
	switch status {
	case Limited:
		return 4
	case Error:
		return 3
	case Stale:
		return 2
	case Available:
		return 1
	default:
		return 0
	}
}
