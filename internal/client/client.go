// Package client talks to the running Devpeek daemon. It is shared by the
// CLI and the MCP server. It also owns the daemon.json connection file.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/dineshanjana/devpeek/internal/config"
)

// ErrNotRunning means no daemon is reachable.
var ErrNotRunning = errors.New("Devpeek isn't running. Start it with: devpeek start --open http://localhost:3000")

// Info is the content of ~/.devpeek/daemon.json.
type Info struct {
	PID       int       `json:"pid"`
	Port      int       `json:"port"`
	Token     string    `json:"token"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
}

// ReadInfo reads daemon.json.
func ReadInfo() (Info, error) {
	var info Info
	data, err := os.ReadFile(config.DaemonFilePath())
	if err != nil {
		return info, err
	}
	err = json.Unmarshal(data, &info)
	return info, err
}

// WriteInfo writes daemon.json readable only by the current user.
func WriteInfo(info Info) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmp := config.DaemonFilePath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, config.DaemonFilePath())
}

// RemoveInfo deletes daemon.json if it still belongs to pid.
func RemoveInfo(pid int) {
	if info, err := ReadInfo(); err == nil && info.PID == pid {
		_ = os.Remove(config.DaemonFilePath())
	}
}

// Client is an API client.
type Client struct {
	Info Info
	base string
	http *http.Client
}

// APIError is a non-2xx response from the daemon.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// New creates a client from daemon.json. It does not contact the daemon.
func New() (*Client, error) {
	info, err := ReadInfo()
	if err != nil {
		return nil, ErrNotRunning
	}
	return &Client{
		Info: info,
		base: fmt.Sprintf("http://127.0.0.1:%d", info.Port),
		http: &http.Client{},
	}, nil
}

// Ping checks the daemon is alive.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var out map[string]any
	return c.Get(ctx, "/v1/status", nil, &out)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any) (*http.Response, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Info.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrNotRunning
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, ErrNotRunning
		}
		return nil, &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	return resp, nil
}

// Get performs a GET and decodes JSON into out.
func (c *Client) Get(ctx context.Context, path string, q url.Values, out any) error {
	resp, err := c.do(ctx, http.MethodGet, path, q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

// Post performs a POST with a JSON body and decodes JSON into out.
func (c *Client) Post(ctx context.Context, path string, body, out any) error {
	resp, err := c.do(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Raw performs a GET and returns the response for streaming.
func (c *Client) Raw(ctx context.Context, path string, q url.Values) (*http.Response, error) {
	return c.do(ctx, http.MethodGet, path, q, nil)
}

// Delete performs a DELETE.
func (c *Client) Delete(ctx context.Context, path string) error {
	resp, err := c.do(ctx, http.MethodDelete, path, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
