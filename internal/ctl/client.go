package ctl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// client is the thin HTTP client for the host's loopback /ctl/v1 API. It keeps
// the HTTP status code on every failure so Run can map it to a stable exit code.
type client struct {
	baseURL string
	token   string
	http    *http.Client
}

func newClient(listen, token string) *client {
	return &client{
		baseURL: hostBaseURL(listen),
		token:   token,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// hostBaseURL accepts either "host:port" from runtime.json or an explicit URL.
func hostBaseURL(listen string) string {
	listen = strings.TrimRight(strings.TrimSpace(listen), "/")
	if strings.HasPrefix(listen, "http://") || strings.HasPrefix(listen, "https://") {
		return listen
	}
	return "http://" + listen
}

type pingResult struct {
	Version      string `json:"version"`
	PID          int    `json:"pid"`
	Listen       string `json:"listen"`
	StartedAt    string `json:"startedAt"`
	PanelVersion string `json:"panelVersion"`
}

type pluginList struct {
	RunnerConfigured bool           `json:"runnerConfigured"`
	Plugins          []pluginStatus `json:"plugins"`
}

type pluginStatus struct {
	PluginID       string `json:"pluginId"`
	DisplayName    string `json:"displayName"`
	Version        string `json:"version"`
	Runtime        string `json:"runtime"`
	Autostart      bool   `json:"autostart"`
	InstalledAt    string `json:"installedAt"`
	Entry          string `json:"entry"`
	ExecutableHash string `json:"executableHash"`
	PackageHash    string `json:"packageHash"`
	Registered     bool   `json:"registered"`
	Running        bool   `json:"running"`
	PID            int    `json:"pid"`
	StartedAt      string `json:"startedAt"`
	ExitCode       *int   `json:"exitCode"`
	ExitedAt       string `json:"exitedAt"`
	StatusError    string `json:"statusError,omitempty"`
}

type logsResult struct {
	PluginID string `json:"pluginId"`
	Tail     int    `json:"tail"`
	Log      string `json:"log"`
}

// apiError is a non-2xx host response. Code is the host's error envelope code
// when the body carried one.
type apiError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("host returned HTTP %d", e.StatusCode)
}

func (c *client) Ping(ctx context.Context) (pingResult, error) {
	var result pingResult
	err := c.request(ctx, http.MethodGet, "/ctl/v1/ping", &result)
	return result, err
}

func (c *client) List(ctx context.Context) (pluginList, error) {
	var result pluginList
	err := c.request(ctx, http.MethodGet, "/ctl/v1/plugins", &result)
	return result, err
}

func (c *client) Status(ctx context.Context, pluginID string) (pluginStatus, error) {
	var result pluginStatus
	err := c.request(ctx, http.MethodGet, c.pluginPath(pluginID), &result)
	return result, err
}

func (c *client) Start(ctx context.Context, pluginID string) (pluginStatus, error) {
	return c.action(ctx, http.MethodPost, pluginID, "start")
}

func (c *client) Stop(ctx context.Context, pluginID string) (pluginStatus, error) {
	return c.action(ctx, http.MethodPost, pluginID, "stop")
}

func (c *client) Restart(ctx context.Context, pluginID string) (pluginStatus, error) {
	return c.action(ctx, http.MethodPost, pluginID, "restart")
}

func (c *client) action(ctx context.Context, method, pluginID, action string) (pluginStatus, error) {
	var result pluginStatus
	err := c.request(ctx, method, c.pluginPath(pluginID)+"/"+action, &result)
	return result, err
}

func (c *client) Logs(ctx context.Context, pluginID string, tail int) (logsResult, error) {
	var result logsResult
	path := c.pluginPath(pluginID) + "/logs?tail=" + strconv.Itoa(tail)
	err := c.request(ctx, http.MethodGet, path, &result)
	return result, err
}

func (c *client) pluginPath(pluginID string) string {
	return "/ctl/v1/plugins/" + pluginID
}

func (c *client) request(ctx context.Context, method, path string, out any) error {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("X-RelayBot-Ctl-Client", "pid="+strconv.Itoa(os.Getpid()))
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return decodeAPIError(response.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("解析宿主响应失败：%w", err)
	}
	return nil
}

func decodeAPIError(status int, data []byte) *apiError {
	apiErr := &apiError{StatusCode: status, Message: strings.TrimSpace(string(data))}
	var envelope errorEnvelope
	if json.Unmarshal(data, &envelope) == nil && envelope.Error.Code != "" {
		apiErr.Code = envelope.Error.Code
		if envelope.Error.Message != "" {
			apiErr.Message = envelope.Error.Message
		}
	}
	return apiErr
}
