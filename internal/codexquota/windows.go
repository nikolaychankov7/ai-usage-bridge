package codexquota

import (
	"encoding/json"
	"math"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

type rateLimits struct {
	Legacy json.RawMessage            `json:"rateLimits"`
	ByID   map[string]json.RawMessage `json:"rateLimitsByLimitId"`
}

func (limits rateLimits) observation(observed time.Time) (quota.Observation, error) {
	// The multi-bucket view is authoritative when present. The legacy view
	// predates bucket IDs; accept an omitted ID there for older servers.
	raw := limits.Legacy
	if limits.ByID != nil {
		raw = limits.ByID["codex"]
	}
	if len(raw) == 0 || string(raw) == "null" {
		return quota.Observation{Reason: quota.NoObservation}, nil
	}
	var bucket struct {
		ID        *string         `json:"limitId"`
		Primary   json.RawMessage `json:"primary"`
		Secondary json.RawMessage `json:"secondary"`
	}
	if !decodeObject(raw, &bucket) {
		return quota.Observation{}, errMalformed
	}
	if bucket.ID != nil && *bucket.ID != "codex" {
		if limits.ByID != nil {
			return quota.Observation{}, errMalformed
		}
		return quota.Observation{Reason: quota.NoObservation}, nil
	}

	obs := quota.Observation{Scope: quota.Subscription, ObservedAt: observed, MaxAge: maxAge}
	for _, slot := range []struct {
		id  quota.WindowID
		raw json.RawMessage
	}{
		{quota.Primary, bucket.Primary},
		{quota.Secondary, bucket.Secondary},
	} {
		if len(slot.raw) != 0 && string(slot.raw) != "null" {
			obs.Windows = append(obs.Windows, parseWindow(slot.id, slot.raw))
		}
	}
	return obs, nil
}

func parseWindow(id quota.WindowID, raw json.RawMessage) quota.WindowObservation {
	var fields struct {
		Used     *int32 `json:"usedPercent"`
		Duration *int64 `json:"windowDurationMins"`
		Reset    *int64 `json:"resetsAt"`
	}
	if !decodeObject(raw, &fields) ||
		fields.Duration != nil && (*fields.Duration <= 0 || *fields.Duration > math.MaxInt64/60) ||
		fields.Reset != nil && (*fields.Reset <= 0 || *fields.Reset >= 253402300800) { // Start of UTC year 10000.
		// The shared contract marks negative durations malformed and
		// suppresses every field of that window while preserving siblings.
		return quota.WindowObservation{ID: id, DurationSeconds: -1}
	}
	w := quota.WindowObservation{ID: id}
	if fields.Used != nil {
		used := float64(*fields.Used)
		w.UsedPercent, w.Evidence = &used, quota.Reported
	}
	if fields.Duration != nil {
		w.DurationSeconds = *fields.Duration * 60
	}
	if fields.Reset != nil {
		w.ResetAt = time.Unix(*fields.Reset, 0).UTC()
	}
	return w
}
