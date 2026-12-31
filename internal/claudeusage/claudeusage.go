// Package claudeusage reads subscription quota by running the installed Claude
// Code CLI and sending its built-in /usage command.
//
// It uses the user's existing Claude Code sign-in and never reads or stores a
// token. The CLI does not report when the provider measured a value, so every
// reading is marked estimated. Failed reads are retried with a bounded backoff;
// security or cost violations stop the reader until its state is reset.
package claudeusage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/childpath"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/privatefs"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const (
	// Interval is the least time between two reads, across restarts.
	Interval = 10 * time.Minute
	// MaxAge bounds how long a reading is shown.
	MaxAge = 15 * time.Minute
	// ReadTimeout bounds the CLI processes of one read.
	ReadTimeout = 30 * time.Second
	// maxWait bounds the wait after failures in a row.
	maxWait = time.Hour

	command    = "usage"
	dirName    = "claude-usage"
	refreshGap = time.Minute
	stateLimit = 4 << 10

	maxFrame    = 1 << 20
	maxBytes    = 4 << 20
	maxFrames   = 256
	maxStatus   = 64 << 10
	sessionSpan = 5*time.Hour + 10*time.Minute
	weeklySpan  = 7*24*time.Hour + time.Hour
)

var (
	errConfig  = errors.New("unusable Claude usage configuration")
	errState   = errors.New("unreadable Claude usage state")
	reasonText = regexp.MustCompile(`^[a-z_]{1,40}$`)
)

// failure is a fixed code that holds no account data.
type failure string

func (f failure) Error() string { return "Claude usage read rejected: " + string(f) }

// Config names the installed Claude Code CLI and its configuration directory.
// An empty ConfigDir lets Claude select its default profile.
type Config struct {
	Executable string
	ConfigDir  string
	Refresh    bool
}

type RefreshResult string

const (
	RefreshQueued      RefreshResult = "queued"
	RefreshUpdated     RefreshResult = "updated"
	RefreshFailed      RefreshResult = "failed"
	RefreshUnavailable RefreshResult = "unavailable"
)

type Status struct {
	Health  string
	Refresh RefreshResult
	Last    quota.Observation
}

// Provider implements quota.Provider.
type Provider struct {
	config      Config
	home, user  string
	dir         string
	now         func() time.Time
	diagnostics io.Writer

	mu     sync.Mutex
	status Status
}

var _ quota.Provider = (*Provider)(nil)

type window struct {
	Used    float64    `json:"used_percent"`
	ResetAt *time.Time `json:"resets_at,omitempty"`
}

type sample struct {
	ObservedAt time.Time `json:"observed_at"`
	FiveHour   window    `json:"five_hour"`
	Weekly     window    `json:"weekly"`
}

type record struct {
	Version     int       `json:"version"`
	AttemptedAt time.Time `json:"attempted_at"`
	Failures    int       `json:"failures,omitempty"`
	Retry       string    `json:"retry,omitempty"`
	Stopped     string    `json:"stopped,omitempty"`
	Sample      *sample   `json:"sample,omitempty"`
	Previous    *sample   `json:"previous,omitempty"`
}

// New checks the configuration. It reads nothing and runs nothing.
func New(config Config, aiUsageBridgeDir, home, user string, now func() time.Time, diagnostics io.Writer) (*Provider, error) {
	paths := []string{config.Executable, aiUsageBridgeDir, home}
	if config.ConfigDir != "" {
		paths = append(paths, config.ConfigDir)
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return nil, errConfig
		}
	}
	if user == "" || strings.ContainsAny(user, "/\x00") {
		return nil, errConfig
	}
	if diagnostics == nil {
		diagnostics = io.Discard
	}
	return &Provider{
		config: config, home: home, user: user,
		dir: filepath.Join(aiUsageBridgeDir, dirName),
		now: now, diagnostics: diagnostics,
		status: Status{Health: "no reading yet"},
	}, nil
}

// signInOnly reports a read that ended at the local sign-in check.
func (r record) signInOnly() bool {
	switch r.Retry {
	case "not_signed_in", "pay_per_use", "not_a_subscription_sign_in":
		return true
	}
	return false
}

func (r record) wait() time.Duration {
	// Notice a new sign-in soon; the check makes no usage request.
	if r.signInOnly() {
		return Interval
	}
	return min(Interval<<min(max(r.Failures-1, 0), 3), maxWait)
}

func (p *Provider) profile() (key, configDir, previousStateName string) {
	configDir = p.config.ConfigDir
	dir := configDir
	if dir == "" {
		dir = filepath.Join(p.home, ".claude")
	}
	// A symlink can point to a different profile after the last read.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if configDir != "" {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(p.home+"\x00"+dir))), dir, ""
	}
	// Claude can use different credentials when ~/.claude is set explicitly.
	// Keep that profile's cache separate from the implicit default.
	previousStateName = fmt.Sprintf("state-%x.json", sha256.Sum256([]byte(p.home+"\x00"+dir)))
	key = fmt.Sprintf("%x", sha256.Sum256([]byte(p.home+"\x00\x00"+dir)))
	return key, "", previousStateName
}

// Observe returns the saved reading and performs at most one read when due.
func (p *Provider) Observe(ctx context.Context) (quota.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = Status{}
	profile, configDir, previousStateName := p.profile()
	stateName, pending := "state-"+profile+".json", "state-"+profile+".next"
	refreshName := "refresh-" + profile
	if p.config.Refresh {
		p.status.Refresh = RefreshFailed
		if ctx.Err() == nil && privatefs.Request(p.dir, refreshName) == nil {
			p.status.Refresh = RefreshQueued
		}
	}
	none := quota.Observation{Source: quota.ClaudeUsageReport}
	store, err := privatefs.Open(p.dir)
	if err != nil {
		p.status.Health = "state unavailable"
		return none, err
	}
	defer store.Close()
	saved, err := readRecord(store, stateName, previousStateName)
	if err != nil {
		if errors.Is(err, errState) {
			p.status.Health = "state unreadable"
			if p.config.Refresh {
				p.status.Refresh = RefreshUnavailable
			}
			none.Reason = quota.Malformed
			return none, nil
		}
		p.status.Health = "state unavailable"
		return none, err
	}

	now := p.now().UTC()
	_, requestErr := store.Read(refreshName, 0)
	requested := requestErr == nil
	if saved.Stopped != "" {
		if requested {
			_ = store.Remove(refreshName)
		}
		if p.config.Refresh {
			p.status.Refresh = RefreshUnavailable
		}
	} else if ctx.Err() == nil {
		elapsed := now.Sub(saved.AttemptedAt)
		due := saved.AttemptedAt.IsZero() || elapsed >= saved.wait() ||
			requested && (saved.Failures == 0 || saved.signInOnly()) && elapsed >= refreshGap
		if due {
			// Save the attempt before consuming the request and starting the CLI.
			saved.AttemptedAt = now
			if err := store.SaveAs(stateName, pending, saved); err != nil {
				p.status.Health = "state unavailable"
				return none, err
			}
			if requested {
				_ = store.Remove(refreshName)
			}
			got, readErr := p.read(ctx, now, configDir)
			if readErr != nil {
				p.fail(&saved, readErr, p.now().UTC())
			} else {
				saved.Sample, saved.Previous, saved.Failures, saved.Retry = got, nil, 0, ""
			}
			if p.config.Refresh {
				p.status.Refresh = RefreshFailed
			}
			if err := store.SaveAs(stateName, pending, saved); err != nil {
				p.status.Health = "state unavailable"
				return none, err
			}
			if p.config.Refresh && (readErr == nil || saved.Retry == "pay_per_use") {
				p.status.Refresh = RefreshUpdated
			}
		}
	}
	p.status.Health = health(saved, p.now().UTC())
	last := saved.Sample
	if last == nil {
		last = saved.Previous
	}
	p.status.Last = observation(record{Sample: last})
	return observation(saved), nil
}

// Status returns the outcome of the last Observe and its scoped fallback.
func (p *Provider) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

func readRecord(store *privatefs.Store, stateName, previousStateName string) (record, error) {
	raw, err := store.Read(stateName, stateLimit)
	if errors.Is(err, os.ErrNotExist) {
		saved := record{Version: 1}
		// Retain safety stops from old state, without using readings or sign-in
		// failures recorded when this reader selected a different profile.
		for _, name := range []string{previousStateName, "state.json"} {
			if name == "" {
				continue
			}
			var legacy struct{ Stopped string }
			if raw, err := store.Read(name, stateLimit); err == nil &&
				json.Unmarshal(raw, &legacy) == nil && hardStop(legacy.Stopped) {
				saved.Stopped = legacy.Stopped
				break
			}
		}
		return saved, nil
	}
	if err != nil {
		return record{}, err
	}
	var saved record
	if json.Unmarshal(raw, &saved) != nil || saved.Version != 1 {
		return record{}, errState
	}
	// Earlier releases stopped for good on this sign-in.
	if saved.Stopped == "not_a_subscription_sign_in" {
		saved.Stopped, saved.AttemptedAt = "", time.Time{}
	}
	return saved, nil
}

func (p *Provider) read(ctx context.Context, started time.Time, configDir string) (*sample, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	for _, name := range []string{"work", "tmp"} {
		path := filepath.Join(p.dir, name)
		if err := os.MkdirAll(path, 0700); err != nil || !privateDir(path) {
			return nil, failure("directory_not_private")
		}
	}
	guard, modelURL, err := modelGuard()
	if err != nil {
		return nil, failure("model_guard_unavailable")
	}
	defer guard.Close()
	cli := &cli{provider: p, configDir: configDir, guard: guard, modelURL: modelURL}
	if err := cli.checkSignIn(ctx); err != nil {
		return nil, err
	}
	got, err := cli.usage(ctx)
	if err != nil {
		return nil, err
	}
	got.ObservedAt = started
	return got, nil
}

func privateDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// modelGuard holds a loopback port that is bound and never listens. Model
// requests carry the sign-in token to ANTHROPIC_BASE_URL, so no process may
// accept them.
func modelGuard() (*os.File, string, error) {
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, "", err
	}
	holder := os.NewFile(uintptr(fd), "model-guard")
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		holder.Close()
		return nil, "", err
	}
	address, err := syscall.Getsockname(fd)
	local, ok := address.(*syscall.SockaddrInet4)
	if err != nil || !ok || local.Port == 0 {
		holder.Close()
		return nil, "", errors.New("no local port")
	}
	return holder, fmt.Sprintf("http://127.0.0.1:%d", local.Port), nil
}

type cli struct {
	provider  *Provider
	configDir string
	guard     *os.File
	modelURL  string
	version   string
}

func (c *cli) command(ctx context.Context, args ...string) *exec.Cmd {
	p := c.provider
	cmd := exec.CommandContext(ctx, p.config.Executable, args...)
	cmd.Dir = filepath.Join(p.dir, "work")
	cmd.Env = []string{
		"HOME=" + p.home, "USER=" + p.user, "LOGNAME=" + p.user, "PATH=" + childpath.For(p.config.Executable),
		"TMPDIR=" + filepath.Join(p.dir, "tmp"),
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"ENABLE_CLAUDEAI_MCP_SERVERS=false",
		"ANTHROPIC_BASE_URL=" + c.modelURL, "CLAUDE_CODE_MAX_RETRIES=0",
	}
	if c.configDir != "" {
		cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+c.configDir)
	}
	cmd.ExtraFiles = []*os.File{c.guard}
	cmd.WaitDelay = time.Second
	return cmd
}

func notStarted(ctx context.Context) error {
	if ctx.Err() != nil {
		return failure("timeout")
	}
	return failure("cli_not_started")
}

type object map[string]json.RawMessage

func (o object) text(key string) string {
	var value string
	if json.Unmarshal(o[key], &value) != nil {
		return ""
	}
	return value
}

func (o object) object(key string) object {
	var value object
	if json.Unmarshal(o[key], &value) != nil {
		return nil
	}
	return value
}

func (o object) list(key string) ([]object, bool) {
	var value []object
	if json.Unmarshal(o[key], &value) != nil || value == nil {
		return nil, false
	}
	return value, true
}

func (o object) number(key string) (float64, bool) {
	var value *float64
	if json.Unmarshal(o[key], &value) != nil || value == nil {
		return 0, false
	}
	return *value, true
}

func (o object) is(key, literal string) bool { return string(o[key]) == literal }

func (o object) absent(key string) bool { return o[key] == nil || o.is(key, "null") }

func (c *cli) checkSignIn(ctx context.Context) error {
	cmd := c.command(ctx, "auth", "status", "--json")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return notStarted(ctx)
	}
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	raw, readErr := io.ReadAll(io.LimitReader(out, maxStatus+1))
	_, _ = io.Copy(io.Discard, out)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return failure("timeout")
	}
	var status object
	if readErr != nil || len(raw) > maxStatus || json.Unmarshal(raw, &status) != nil {
		return failure("auth_status_unreadable")
	}
	switch {
	case waitErr != nil || !status.is("loggedIn", "true"):
		return failure("not_signed_in")
	case slices.Contains([]string{"api_key", "api_key_helper", "third_party"}, status.text("authMethod")):
		return failure("pay_per_use")
	case status.text("authMethod") != "claude.ai" || status.text("apiProvider") != "firstParty":
		return failure("not_a_subscription_sign_in")
	}
	return nil
}

func (c *cli) usage(ctx context.Context) (got *sample, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := c.command(ctx, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--setting-sources=", "--strict-mcp-config", "--tools", "",
		"--safe-mode", "--no-chrome", "--permission-prompts", "none")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, notStarted(ctx)
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, notStarted(ctx)
	}
	deadline := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	defer func() {
		_ = in.Close()
		if err != nil {
			cancel()
		}
		_, _ = io.Copy(io.Discard, out)
		_ = cmd.Wait()
		deadline()
	}()

	lines := bufio.NewScanner(io.LimitReader(out, maxBytes))
	lines.Buffer(make([]byte, 4096), maxFrame)
	frames := 0
	next := func() (object, error) {
		if frames++; frames > maxFrames {
			return nil, failure("too_much_output")
		}
		if !lines.Scan() {
			switch {
			case ctx.Err() != nil:
				return nil, failure("timeout")
			case errors.Is(lines.Err(), bufio.ErrTooLong):
				return nil, failure("too_much_output")
			}
			return nil, failure("process_ended_early")
		}
		var message object
		if json.Unmarshal(lines.Bytes(), &message) != nil || message == nil {
			return nil, failure("output_not_json")
		}
		return message, nil
	}
	send := func(message any) error {
		if json.NewEncoder(in).Encode(message) != nil {
			return failure("process_ended_early")
		}
		return nil
	}

	if err := send(map[string]any{"type": "control_request", "request_id": "init",
		"request": map[string]string{"subtype": "initialize"}}); err != nil {
		return nil, err
	}
	if err := c.checkInitialize(next); err != nil {
		return nil, err
	}
	if err := send(map[string]any{"type": "user", "parent_tool_use_id": nil, "session_id": "",
		"message": map[string]string{"role": "user", "content": "/" + command}}); err != nil {
		return nil, err
	}

	var reports []object
	var result object
	initialized := false
	for result == nil {
		message, err := next()
		if err != nil {
			return nil, err
		}
		switch message.text("type") {
		case "system":
			if message.text("subtype") != "init" {
				continue
			}
			initialized = true
			if err := c.checkSession(message); err != nil {
				return nil, err
			}
		case "assistant":
			if message.object("message").text("model") != "<synthetic>" {
				return nil, failure("unexpected_inference")
			}
			if !message.absent("usage_report") {
				reports = append(reports, message.object("usage_report"))
			}
		case "stream_event", "rate_limit_event", "control_request":
			return nil, failure("unexpected_message")
		case "result":
			result = message
		}
	}
	for _, key := range []string{"num_turns", "duration_api_ms", "total_cost_usd"} {
		if value, ok := result.number(key); !ok || value != 0 {
			return nil, failure("unexpected_inference")
		}
	}
	if !result.absent("modelUsage") && !result.is("modelUsage", "{}") {
		return nil, failure("unexpected_inference")
	}
	switch {
	case !result.is("is_error", "false") || !initialized:
		return nil, failure("result_error")
	case len(reports) != 1:
		return nil, failure("usage_report_missing")
	}
	rows, ok := reports[0].object("rate_limits").list("limits")
	if !ok {
		return nil, failure("quota_not_returned")
	}
	return parseWindows(rows, c.provider.now())
}

func (c *cli) checkInitialize(next func() (object, error)) error {
	var message object
	for message.text("type") != "control_response" {
		var err error
		if message, err = next(); err != nil {
			return err
		}
		if kind := message.text("type"); kind != "system" && kind != "control_response" {
			return failure("output_before_prompt")
		}
	}
	reply := message.object("response")
	if reply.text("subtype") != "success" || reply.text("request_id") != "init" {
		return failure("initialize_failed")
	}
	info := reply.object("response")
	version := info.text("claude_code_version")
	if version == "" {
		return failure("version_mismatch")
	}
	if c.version == "" {
		c.version = version
	} else if c.version != version {
		return failure("version_mismatch")
	}
	commands, _ := info.list("commands")
	var named []object
	for _, candidate := range commands {
		var aliases []string
		_ = json.Unmarshal(candidate["aliases"], &aliases)
		if candidate.text("name") == command || slices.Contains(aliases, command) {
			named = append(named, candidate)
		}
	}
	if len(named) != 1 || named[0].text("name") != command || !named[0].is("builtin", "true") {
		return failure("usage_command_unavailable")
	}
	account := info.object("account")
	if account.text("apiProvider") != "firstParty" ||
		!account.absent("apiKeySource") && account.text("apiKeySource") != "none" {
		return failure("unexpected_credential_source")
	}
	if account.absent("email") || account.text("email") == "" {
		return failure("unexpected_credential_source")
	}
	return nil
}

func (c *cli) checkSession(message object) error {
	var plugins []object
	if !message.absent("plugins") && json.Unmarshal(message["plugins"], &plugins) != nil {
		return failure("session_not_clean")
	}
	for _, key := range []string{"tools", "mcp_servers"} {
		if !bytes.Equal(message[key], []byte("[]")) {
			return failure("session_not_clean")
		}
	}
	if slices.ContainsFunc(plugins, func(plugin object) bool { return plugin.text("path") != "builtin" }) ||
		message.text("apiKeySource") != "none" || c.version == "" ||
		message.text("claude_code_version") != c.version {
		return failure("session_not_clean")
	}
	return nil
}

func parseWindows(rows []object, now time.Time) (*sample, error) {
	fiveHour, err := parseWindow(rows, "session", sessionSpan, now)
	if err != nil {
		return nil, err
	}
	weekly, err := parseWindow(rows, "weekly_all", weeklySpan, now)
	if err != nil {
		return nil, err
	}
	return &sample{FiveHour: fiveHour, Weekly: weekly}, nil
}

func parseWindow(rows []object, kind string, span time.Duration, now time.Time) (window, error) {
	var matching []object
	for _, row := range rows {
		if row.text("kind") == kind {
			matching = append(matching, row)
		}
	}
	if len(matching) != 1 {
		return window{}, failure("window_missing_or_duplicated")
	}
	row := matching[0]
	used, ok := row.number("percent")
	if !ok || !(used >= 0 && used <= 100) {
		return window{}, failure("percent_invalid")
	}
	if row.absent("resets_at") {
		if used != 0 {
			return window{}, failure("reset_missing")
		}
		return window{Used: used}, nil
	}
	reset, err := time.Parse(time.RFC3339, row.text("resets_at"))
	switch {
	case err != nil:
		return window{}, failure("reset_unreadable")
	case !reset.After(now):
		return window{}, failure("reset_expired")
	case reset.Sub(now) > span:
		return window{}, failure("reset_too_far")
	}
	reset = reset.UTC()
	return window{Used: used, ResetAt: &reset}, nil
}

func transient(code string) bool {
	switch code {
	case "timeout", "quota_not_returned", "reset_expired":
		return true
	}
	return false
}

func hardStop(code string) bool {
	switch code {
	case "unexpected_inference", "unexpected_message", "unexpected_credential_source",
		"session_not_clean", "output_before_prompt", "usage_command_unavailable", "version_mismatch":
		return true
	}
	return false
}

func codeOf(err error) string {
	code := failure("internal_error")
	errors.As(err, &code)
	return string(code)
}

func (p *Provider) fail(saved *record, err error, now time.Time) {
	code := codeOf(err)
	if hardStop(code) {
		saved.Stopped, saved.Sample, saved.Previous, saved.Retry, saved.Failures = code, nil, nil, "", 0
		fmt.Fprintf(p.diagnostics, "ai-usage-bridge: Claude usage reader stopped (%s)\n", code)
		return
	}
	if !transient(code) && saved.Sample != nil {
		saved.Previous, saved.Sample = saved.Sample, nil
	}
	saved.Failures++
	saved.Retry, saved.AttemptedAt = code, now
	fmt.Fprintf(p.diagnostics, "ai-usage-bridge: Claude usage read failed (%s), next read in %v (failure %d)\n",
		code, saved.wait(), saved.Failures)
}

func savedReason(text string) string {
	if !reasonText.MatchString(text) {
		return "unrecognized"
	}
	return text
}

func health(saved record, now time.Time) string {
	switch {
	case saved.Stopped != "":
		return "stopped (" + savedReason(saved.Stopped) + ")"
	case saved.Retry != "":
		return "retrying (" + savedReason(saved.Retry) + ")"
	case saved.Sample == nil:
		return "no reading yet"
	case now.Sub(saved.Sample.ObservedAt) >= MaxAge:
		return "reading expired"
	}
	return "ok"
}

func observation(saved record) quota.Observation {
	obs := quota.Observation{Source: quota.ClaudeUsageReport}
	switch {
	case saved.Sample == nil && saved.Retry == "not_signed_in":
		obs.Reason = quota.NoSession
	case saved.Sample == nil && saved.Retry == "pay_per_use":
		obs.Reason = quota.PayPerUse
	case saved.Stopped != "":
		obs.Reason = quota.Unavailable
	case saved.Sample == nil && saved.Retry != "":
		obs.Reason = quota.Unavailable
	case saved.Sample == nil:
		obs.Reason = quota.NoObservation
	default:
		obs.Scope, obs.ObservedAt, obs.MaxAge = quota.Subscription, saved.Sample.ObservedAt, MaxAge
		for _, w := range []struct {
			id    quota.WindowID
			value window
		}{{quota.FiveHour, saved.Sample.FiveHour}, {quota.Weekly, saved.Sample.Weekly}} {
			used := w.value.Used
			out := quota.WindowObservation{ID: w.id, UsedPercent: &used, Evidence: quota.Estimated}
			if w.value.ResetAt != nil {
				out.ResetAt = *w.value.ResetAt
			}
			obs.Windows = append(obs.Windows, out)
		}
	}
	return obs
}
