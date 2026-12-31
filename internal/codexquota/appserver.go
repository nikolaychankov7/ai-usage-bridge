// Package codexquota reads subscription usage from an installed Codex CLI.
package codexquota

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/codexrpc"
	"github.com/nikolaychankov7/ai-usage-bridge/internal/quota"
)

const (
	readTimeout = 8 * time.Second
	maxAge      = 3 * time.Minute
	maxFrame    = 256 << 10
	maxBytes    = 512 << 10
	maxFrames   = 64
)

var (
	errReadFailed  = codexrpc.ErrReadFailed
	errMalformed   = codexrpc.ErrMalformed
	errUnsupported = codexrpc.ErrUnsupported
	errConfig      = errors.New("Codex CLI and home must be absolute paths")
	decodeObject   = codexrpc.DecodeObject
)

type Provider struct {
	// executable is the absolute path to the installed native CLI.
	executable string
	home       string
}

var _ quota.Provider = Provider{}

func New(executable, home string) (Provider, error) {
	if !filepath.IsAbs(executable) || !filepath.IsAbs(home) ||
		strings.ContainsRune(executable, 0) || strings.ContainsRune(home, 0) {
		return Provider{}, errConfig
	}
	return Provider{executable: executable, home: home}, nil
}

func (p Provider) Observe(ctx context.Context) (quota.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var obs quota.Observation
	err := codexrpc.Start(ctx, p.executable, p.home, func(in io.Writer, out io.Reader) (err error) {
		obs, err = readObservation(in, out, time.Now)
		return err
	})
	switch {
	case errors.Is(err, os.ErrNotExist):
		return quota.Observation{Reason: quota.Unavailable}, nil
	case ctx.Err() != nil:
		return quota.Observation{}, errReadFailed
	case errors.Is(err, errMalformed):
		return quota.Observation{Reason: quota.Malformed}, nil
	case errors.Is(err, errUnsupported):
		return quota.Observation{Reason: quota.SourceUnsupported}, nil
	default:
		return obs, err
	}
}

func readObservation(in io.Writer, out io.Reader, now func() time.Time) (quota.Observation, error) {
	server := codexrpc.NewClient(in, out, codexrpc.Limits{Frame: maxFrame, Total: maxBytes, Frames: maxFrames})
	if err := server.Initialize("ai_usage_bridge_quota"); err != nil {
		return quota.Observation{}, err
	}

	var account struct {
		RequiresOpenAIAuth *bool `json:"requiresOpenaiAuth"`
		Account            *struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	err := server.Call(codexrpc.Request{Method: "account/read", ID: 2, Params: json.RawMessage(`{"refreshToken":false}`)}, &account)
	if err != nil {
		return quota.Observation{}, err
	}
	switch {
	case account.RequiresOpenAIAuth == nil:
		return quota.Observation{}, errMalformed
	case account.Account == nil:
		return quota.Observation{Reason: quota.NoSession}, nil
	case account.Account.Type == "":
		return quota.Observation{}, errMalformed
	case slices.Contains([]string{"apiKey", "amazonBedrock", "gcp"}, account.Account.Type):
		return quota.Observation{Reason: quota.PayPerUse}, nil
	case account.Account.Type != "chatgpt":
		return quota.Observation{Reason: quota.SourceUnsupported}, nil
	}

	var limits rateLimits
	if err := server.Call(codexrpc.Request{Method: "account/rateLimits/read", ID: 3}, &limits); err != nil {
		return quota.Observation{}, err
	}
	return limits.observation(now().UTC())
}
