// Package pluginrunner is the host-side client and the runner-side supervisor
// for the plugin runner (the host binary's --mode=runner). The host installs
// packages and records them; the runner owns process start/stop/restart,
// stdout/stderr capture and logs.
package pluginrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// StartRequest is one plugin start. The host fills the registration token and
// host URL into Env; the runner never invents credentials.
//
// Runtime selects how the package runs: process launches Entry as a child
// executable, script loads Entry into the in-process script engine. Manifest is
// the approved installer manifest the script runtime registers with the host.
type StartRequest struct {
	PluginID    string                `json:"pluginId"`
	Entry       string                `json:"entry"`
	Args        []string              `json:"args,omitempty"`
	Env         map[string]string     `json:"env,omitempty"`
	WorkDir     string                `json:"workDir,omitempty"`
	Runtime     string                `json:"runtime,omitempty"`
	Engine      string                `json:"engine,omitempty"`
	Limits      pluginpkg.Limits      `json:"limits,omitempty"`
	Permissions pluginpkg.Permissions `json:"permissions,omitempty"`
	Manifest    []byte                `json:"manifest,omitempty"`

	// Guard is optional. The runner applies it before launching a process so a
	// leftover instance from an earlier host/runner generation cannot run at
	// the same time and fight over registration or a fixed port.
	Guard *GuardSpec `json:"guard,omitempty"`
}

// GuardSpec describes stale instances that must be gone before a process
// starts. The host fills it from the installation record; the runner only ever
// kills processes that match these hints.
type GuardSpec struct {
	// Paths are exact executable paths (the entry and its private executables).
	Paths []string `json:"paths,omitempty"`
	// Root and Names match an executable below Root whose base name is listed,
	// which catches leftovers from an older installed version directory.
	Root  string   `json:"root,omitempty"`
	Names []string `json:"names,omitempty"`
	// Ports are fixed TCP ports the package needs. The runner refuses to start
	// when one is already listening instead of letting two instances conflict.
	Ports []string `json:"ports,omitempty"`
}

// Status is the runner's process view.
type Status struct {
	PluginID  string    `json:"pluginId"`
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	ExitCode  *int      `json:"exitCode,omitempty"`
	ExitedAt  time.Time `json:"exitedAt,omitempty"`
}

// Client talks to one local runner over loopback HTTP.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) Configured() bool {
	return c != nil && c.baseURL != "" && c.token != ""
}

func (c *Client) Start(ctx context.Context, request StartRequest) (Status, error) {
	return c.do(ctx, http.MethodPost, "/v1/plugins/"+request.PluginID+"/start", request)
}

func (c *Client) Stop(ctx context.Context, pluginID string) (Status, error) {
	return c.do(ctx, http.MethodPost, "/v1/plugins/"+pluginID+"/stop", nil)
}

func (c *Client) Restart(ctx context.Context, pluginID string) (Status, error) {
	return c.do(ctx, http.MethodPost, "/v1/plugins/"+pluginID+"/restart", nil)
}

func (c *Client) Status(ctx context.Context, pluginID string) (Status, error) {
	return c.do(ctx, http.MethodGet, "/v1/plugins/"+pluginID+"/status", nil)
}

// Logs returns the last tail lines of one plugin's stdout/stderr log.
func (c *Client) Logs(ctx context.Context, pluginID string, tail int) (string, error) {
	if tail <= 0 || tail > 2000 {
		tail = 200
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+"/v1/plugins/"+pluginID+"/logs?tail="+fmt.Sprint(tail), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.http.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("runner: HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	return string(data), nil
}

func (c *Client) do(ctx context.Context, method, path string, payload any) (Status, error) {
	if !c.Configured() {
		return Status{}, errors.New("runner is not configured")
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return Status{}, err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return Status{}, err
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.http.Do(request)
	if err != nil {
		return Status{}, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return Status{}, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Status{}, fmt.Errorf("runner: HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	var status Status
	if err := json.Unmarshal(data, &status); err != nil {
		return Status{}, err
	}
	return status, nil
}
