// Package codexrpc talks to a one-shot Codex app-server over stdio. It sends
// only the requests its caller names and answers none from the server.
package codexrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/nikolaychankov7/ai-usage-bridge/internal/childpath"
)

var (
	ErrReadFailed  = errors.New("Codex app-server read failed")
	ErrMalformed   = errors.New("malformed Codex app-server response")
	ErrUnsupported = errors.New("Codex app-server method unsupported")
)

// Limits bounds what one connection will read.
type Limits struct {
	Frame, Total, Frames int
}

type Request struct {
	Method string `json:"method"`
	ID     int    `json:"id,omitempty"`
	Params any    `json:"params,omitempty"`
}

type Client struct {
	in     *json.Encoder
	out    *bufio.Scanner
	frames int
}

// NewClient wraps an established pair of streams.
func NewClient(in io.Writer, out io.Reader, limits Limits) *Client {
	c := &Client{
		in:     json.NewEncoder(in),
		out:    bufio.NewScanner(io.LimitReader(out, int64(limits.Total))),
		frames: limits.Frames,
	}
	c.out.Buffer(make([]byte, 4096), limits.Frame)
	return c
}

// Start runs the installed CLI and hands its streams to use. The child
// is stopped and reaped before Start returns. An absent executable is reported
// as os.ErrNotExist.
func Start(ctx context.Context, executable, home string, use func(io.Writer, io.Reader) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "app-server", "--listen", "stdio://",
		"--disable", "hooks", "-c", "analytics.enabled=false")
	// Use the current user's default managed login, without inheriting API
	// keys, auth overrides or a repository's working directory.
	cmd.Dir = "/"
	cmd.Env = []string{"HOME=" + home, "PATH=" + childpath.For(executable)}
	cmd.Stderr = io.Discard
	// Bounds the reap if a descendant keeps a stream open.
	cmd.WaitDelay = time.Second

	in, err := cmd.StdinPipe()
	if err != nil {
		return ErrReadFailed
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return ErrReadFailed
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return os.ErrNotExist
		}
		return ErrReadFailed
	}
	// Closing the pipes on cancellation also bounds a read if a descendant
	// inherited one of them. Only this one-shot child is stopped and reaped.
	stop := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	defer func() {
		_ = in.Close()
		_ = out.Close()
		cancel()
		stop()
		_ = cmd.Wait()
	}()
	return use(in, out)
}

// Initialize performs the app-server handshake.
func (c *Client) Initialize(clientName string) error {
	params := map[string]any{
		"clientInfo":   map[string]string{"name": clientName, "version": "0.1.0"},
		"capabilities": map[string]bool{"explicitGatewayOauth": true},
	}
	var initialized struct {
		UserAgent string `json:"userAgent"`
	}
	if err := c.Call(Request{Method: "initialize", ID: 1, Params: params}, &initialized); err != nil {
		return err
	}
	if initialized.UserAgent == "" {
		return ErrMalformed
	}
	if err := c.in.Encode(Request{Method: "initialized"}); err != nil {
		return ErrReadFailed
	}
	return nil
}

// Call sends one request and decodes the object result of its response.
func (c *Client) Call(req Request, result any) error {
	if err := c.in.Encode(req); err != nil {
		return ErrReadFailed
	}
	for c.frames > 0 && c.out.Scan() {
		c.frames--
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(c.out.Bytes(), &frame) != nil {
			return ErrMalformed
		}
		if frame.Method != "" {
			if frame.Result != nil || frame.Error != nil {
				return ErrMalformed
			}
			if frame.ID != nil {
				// No replies to server-initiated requests (including auth).
				return ErrReadFailed
			}
			continue
		}
		var id int
		if json.Unmarshal(frame.ID, &id) != nil || id != req.ID {
			return ErrMalformed
		}
		if frame.Error != nil {
			var rpcError struct {
				Code *int `json:"code"`
			}
			if frame.Result != nil || json.Unmarshal(frame.Error, &rpcError) != nil || rpcError.Code == nil {
				return ErrMalformed
			}
			if *rpcError.Code == -32601 {
				return ErrUnsupported
			}
			return ErrReadFailed
		}
		if !DecodeObject(frame.Result, result) {
			return ErrMalformed
		}
		return nil
	}
	return ErrReadFailed
}

// DecodeObject decodes a JSON object, rejecting every other kind of value.
func DecodeObject(raw json.RawMessage, target any) bool {
	return len(raw) > 0 && raw[0] == '{' && json.Unmarshal(raw, target) == nil
}
