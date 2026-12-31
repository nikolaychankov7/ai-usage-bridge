package codexquota

import (
	"encoding/json"
	"testing"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

func TestWindowProjection(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          quota.Status
		wantPrimary   quota.Status
		wantSecondary quota.Status
	}{
		{"legacy with omitted ID", `{"rateLimits":{"primary":{"usedPercent":0}}}`, quota.Available, quota.Available, ""},
		{"missing used percent", `{"rateLimits":{"primary":{"windowDurationMins":300},"secondary":null}}`, quota.Unknown, quota.Unknown, ""},
		{"other legacy bucket", `{"rateLimits":{"limitId":"other","primary":{"usedPercent":0}}}`, quota.Unknown, "", ""},
		{"other metered bucket only", `{"rateLimits":{"primary":{"usedPercent":0}},"rateLimitsByLimitId":{"other":{}}}`, quota.Unknown, "", ""},
		{"conflicting bucket", `{"rateLimitsByLimitId":{"codex":{"limitId":"other"}}}`, quota.Error, "", ""},
		{"empty snapshot", `{"rateLimits":{}}`, quota.Unknown, "", ""},
		{"nil snapshot", `{"rateLimits":null}`, quota.Unknown, "", ""},
		{"bad percent", `{"rateLimits":{"primary":{"usedPercent":101},"secondary":{"usedPercent":10}}}`, quota.Error, quota.Error, quota.Available},
		{"bad field type", `{"rateLimits":{"primary":{"usedPercent":"0"},"secondary":{"usedPercent":10}}}`, quota.Error, quota.Error, quota.Available},
		{"invalid duration", `{"rateLimits":{"primary":{"usedPercent":0,"windowDurationMins":9223372036854775807}}}`, quota.Error, quota.Error, ""},
		{"millisecond reset", `{"rateLimits":{"primary":{"usedPercent":0,"resetsAt":1796933464000}}}`, quota.Error, quota.Error, ""},
		{"expired reset", `{"rateLimits":{"primary":{"usedPercent":0,"resetsAt":1}}}`, quota.Stale, quota.Stale, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limits rateLimits
			if err := json.Unmarshal([]byte(tc.payload), &limits); err != nil {
				t.Fatal(err)
			}
			obs, err := limits.observation(sampledAt)
			if err == errMalformed {
				obs.Reason, err = quota.Malformed, nil
			}
			p := quota.Normalize(quota.Codex, quota.CodexAppServer, obs, err, sampledAt)
			var primary, secondary quota.Status
			for _, w := range p.Windows {
				switch w.ID {
				case quota.Primary:
					primary = w.Status
				case quota.Secondary:
					secondary = w.Status
				}
				if w.Status != quota.Available && (w.UsedPercent != nil || w.RemainingPercent != nil) {
					t.Fatalf("unusable window included usage: %+v", w)
				}
			}
			if p.Status != tc.want || primary != tc.wantPrimary || secondary != tc.wantSecondary {
				t.Fatalf("status=%s primary=%s secondary=%s", p.Status, primary, secondary)
			}
		})
	}
}
