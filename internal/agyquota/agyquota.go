// Package agyquota reads subscription usage from an installed Antigravity CLI
// via its built-in non-inference `agy usage --json` subcommand.
package agyquota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const (
	readTimeout = 8 * time.Second
	maxAge      = 3 * time.Minute
	maxOutput   = 64 << 10

	fiveHourSeconds = 5 * 3600
	weeklySeconds   = 7 * 24 * 3600
	minimalPATH     = "/usr/bin:/bin:/usr/sbin:/sbin"
)

var (
	errConfig     = errors.New("Antigravity CLI and home must be absolute paths")
	errReadFailed = errors.New("Antigravity quota read failed")
	errMalformed  = errors.New("Antigravity quota output was malformed")
	errNoCommand  = errors.New("Antigravity CLI has no usage command")
)

type Provider struct {
	executable string
	home       string
	run        func(ctx context.Context) ([]byte, error)
	now        func() time.Time
}

var _ quota.Provider = Provider{}

// New creates a read-only Antigravity quota observer backed by the installed
// `agy` executable. It never reads or stores Google tokens.
func New(executable, home string) (Provider, error) {
	if !filepath.IsAbs(executable) || !filepath.IsAbs(home) ||
		strings.ContainsRune(executable, 0) || strings.ContainsRune(home, 0) {
		return Provider{}, errConfig
	}
	p := Provider{executable: executable, home: home, now: time.Now}
	p.run = p.execUsage
	return p, nil
}

func (p Provider) Observe(ctx context.Context) (quota.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	raw, err := p.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, errNoCommand):
			return quota.Observation{Source: quota.AgyUsage, Reason: quota.SourceUnsupported}, nil
		case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
			return quota.Observation{Source: quota.AgyUsage, Reason: quota.Unavailable}, nil
		case errors.Is(err, errMalformed):
			return quota.Observation{Source: quota.AgyUsage, Reason: quota.Malformed}, nil
		default:
			return quota.Observation{Source: quota.AgyUsage}, errReadFailed
		}
	}
	return parseUsage(raw, p.now())
}

func (p Provider) execUsage(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.executable, "usage", "--json")
	cmd.Dir = "/"
	env := []string{"HOME=" + p.home, "PATH=" + minimalPATH}
	if user := os.Getenv("USER"); user != "" {
		env = append(env, "USER="+user)
	}
	if logname := os.Getenv("LOGNAME"); logname != "" {
		env = append(env, "LOGNAME="+logname)
	}
	cmd.Env = env
	cmd.Stdin = nil
	var diagnostics headWriter
	cmd.Stderr = &diagnostics
	cmd.WaitDelay = time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stdout.Close()
		return nil, err
	}
	// A descendant can inherit the pipe after the CLI itself has exited.
	stop := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stop()
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxOutput+1))
	if len(data) > maxOutput {
		cancel()
		_ = cmd.Wait()
		return nil, errMalformed
	}
	// A descendant that keeps stderr open doesn't invalidate the report.
	if waitErr := cmd.Wait(); waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay) {
		if bytes.Contains(diagnostics.head, []byte(`unexpected argument "usage"`)) {
			return nil, errNoCommand
		}
		return nil, waitErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return data, readErr
}

// headWriter keeps the start of a stream and discards the rest.
type headWriter struct{ head []byte }

func (w *headWriter) Write(p []byte) (int, error) {
	w.head = append(w.head, p[:min(len(p), 1024-len(w.head))]...)
	return len(p), nil
}

type usageEnvelope struct {
	Status   string `json:"status"`
	NumTurns *int   `json:"num_turns"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Groups []usageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type usageGroup struct {
	Name    string        `json:"name"`
	Buckets []usageBucket `json:"buckets"`
}

type usageBucket struct {
	ID                string   `json:"id"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

func parseUsage(raw []byte, now time.Time) (quota.Observation, error) {
	obs := quota.Observation{Source: quota.AgyUsage}
	if len(raw) == 0 || len(raw) > maxOutput {
		obs.Reason = quota.Malformed
		return obs, nil
	}
	var env usageEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&env); err != nil {
		obs.Reason = quota.Malformed
		return obs, nil
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		obs.Reason = quota.Malformed
		return obs, nil
	}
	// Reject anything other than a zero-turn built-in usage report so an
	// unexpected prompt or model response can never be accepted as quota.
	if env.Status != "SUCCESS" || env.NumTurns == nil || *env.NumTurns != 0 ||
		env.Command == nil || env.Command.Name != "usage" || env.Command.Data == nil {
		obs.Reason = quota.Malformed
		return obs, nil
	}

	var windows []quota.WindowObservation
	seen := map[quota.WindowID]bool{}
	for _, group := range env.Command.Data.Groups {
		isThirdParty := isThirdPartyGroup(group.Name)
		for _, bucket := range group.Buckets {
			id, duration, ok := mapBucket(bucket.ID, bucket.Window, isThirdParty)
			if !ok || seen[id] {
				continue
			}
			win := quota.WindowObservation{
				ID:              id,
				DurationSeconds: duration,
			}
			if bucket.RemainingFraction != nil {
				frac := *bucket.RemainingFraction
				if math.IsNaN(frac) || math.IsInf(frac, 0) || frac < 0 || frac > 1 {
					obs.Reason = quota.Malformed
					return obs, nil
				}
				rem := frac * 100
				win.RemainingPercent = &rem
				win.Evidence = quota.Reported
			}
			if bucket.ResetTime != "" {
				parsed, err := time.Parse(time.RFC3339, bucket.ResetTime)
				if err != nil {
					obs.Reason = quota.Malformed
					return obs, nil
				}
				// Unused pools report the Unix epoch as a sentinel reset time.
				if parsed.After(time.Unix(0, 0).UTC()) {
					win.ResetAt = parsed.UTC()
				}
			}
			seen[id] = true
			windows = append(windows, win)
		}
	}
	if len(windows) == 0 {
		obs.Reason = quota.NoObservation
		return obs, nil
	}
	obs.Scope = quota.Subscription
	obs.ObservedAt = now.UTC()
	obs.MaxAge = maxAge
	obs.Windows = windows
	return obs, nil
}

func isThirdPartyGroup(name string) bool {
	lower := strings.ToLower(name)
	return strings.Contains(lower, "claude") || strings.Contains(lower, "gpt") || strings.Contains(lower, "third")
}

func mapBucket(id, window string, groupThirdParty bool) (quota.WindowID, int64, bool) {
	lowerID := strings.ToLower(id)
	lowerWindow := strings.ToLower(window)
	thirdParty := groupThirdParty || strings.HasPrefix(lowerID, "3p-")
	switch {
	case lowerID == "gemini-5h" || (!thirdParty && lowerWindow == "5h"):
		return quota.FiveHour, fiveHourSeconds, true
	case lowerID == "gemini-weekly" || (!thirdParty && lowerWindow == "weekly"):
		return quota.Weekly, weeklySeconds, true
	case lowerID == "3p-5h" || (thirdParty && lowerWindow == "5h"):
		return quota.ThirdPartyFiveHour, fiveHourSeconds, true
	case lowerID == "3p-weekly" || (thirdParty && lowerWindow == "weekly"):
		return quota.ThirdPartyWeekly, weeklySeconds, true
	default:
		return "", 0, false
	}
}
