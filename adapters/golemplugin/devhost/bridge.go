package devhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golemwx/sdk"

	"relaybot/adapters/golemplugin/devbridge/protocol"
)

// APIError is an HTTP error returned by the development bridge.
type APIError struct {
	Status    int
	Code      string
	Message   string
	Retryable bool
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Code == "" {
		return fmt.Sprintf("dev bridge returned HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("dev bridge %s: %s", e.Code, e.Message)
}

// Fatal reports whether retrying the same request cannot succeed.
func (e *APIError) Fatal() bool {
	if e == nil {
		return false
	}
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusConflict:
		return e.Code == "plugin_running_locally" || e.Code == "unsupported_capability"
	default:
		return e.Status >= 400 && e.Status < 500 && e.Status != http.StatusRequestTimeout && e.Status != http.StatusTooManyRequests
	}
}

// Bridge is the development host's HTTP/SSE client.
type Bridge struct {
	baseURL string
	token   string
	http    *http.Client
	stream  *http.Client
	logger  *slog.Logger
}

// NewBridge validates a loopback server URL and builds HTTP clients.
func NewBridge(rawURL, token string, logger *slog.Logger) (*Bridge, error) {
	baseURL, err := normalizeServerURL(rawURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("dev bridge token is empty")
	}
	if logger == nil {
		logger = slog.Default()
	}
	transport := &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
	}
	streamTransport := transport.Clone()
	streamTransport.ResponseHeaderTimeout = 10 * time.Second
	return &Bridge{
		baseURL: baseURL,
		token:   token,
		http:    &http.Client{Transport: transport, Timeout: 30 * time.Second},
		stream:  &http.Client{Transport: streamTransport},
		logger:  logger.With("component", "devhost.bridge"),
	}, nil
}

// Register creates a development session.
func (b *Bridge) Register(ctx context.Context, request protocol.RegisterRequest) (protocol.RegisterResponse, error) {
	var response protocol.RegisterResponse
	err := b.doJSON(ctx, http.MethodPost, "/v1/register", request, &response)
	return response, err
}

// PostResult returns the result of one invoke.
func (b *Bridge) PostResult(ctx context.Context, sessionID string, result protocol.ResultRequest) error {
	path := "/v1/sessions/" + url.PathEscape(sessionID) + "/results"
	return b.doJSON(ctx, http.MethodPost, path, result, nil)
}

// HostInvoke calls one host capability on the bridge server. Params and the
// method-specific result travel as JSON, so a new host capability only needs a
// params type and a result type on this side, not another endpoint or client
// method. The server always dispatches to the production hostcap path.
func (b *Bridge) HostInvoke(ctx context.Context, sessionID, method string, params, result any) error {
	encoded, err := json.Marshal(params)
	if err != nil {
		return err
	}
	path := "/v1/sessions/" + url.PathEscape(sessionID) + "/host/invoke"
	request := protocol.HostInvokeRequest{V: protocol.Version, Method: method, Params: encoded}
	var response protocol.HostInvokeResponse
	if err := b.doJSON(ctx, http.MethodPost, path, request, &response); err != nil {
		return err
	}
	if !response.OK {
		if response.Error != nil {
			return response.Error.ToSDK()
		}
		return sdk.NewError(sdk.CategoryInternal, method, "dev bridge returned an empty error")
	}
	if result == nil {
		return nil
	}
	if len(response.Result) == 0 {
		return sdk.NewError(sdk.CategoryInternal, method, "dev bridge returned no result")
	}
	if err := json.Unmarshal(response.Result, result); err != nil {
		return sdk.NewError(sdk.CategoryInternal, method, "decode host result: "+err.Error())
	}
	return nil
}

// Close removes a session on normal shutdown.
func (b *Bridge) Close(ctx context.Context, sessionID string) error {
	path := "/v1/sessions/" + url.PathEscape(sessionID)
	return b.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// Stream consumes SSE frames until the stream ends or handler returns an error.
func (b *Bridge) Stream(ctx context.Context, sessionID string, handler func(protocol.Frame) error) error {
	path := b.baseURL + "/v1/sessions/" + url.PathEscape(sessionID) + "/stream"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+b.token)
	request.Header.Set("Accept", "text/event-stream")
	response, err := b.stream.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return decodeAPIError(response)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var data []byte
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) == 0 {
				continue
			}
			var frame protocol.Frame
			if err := json.Unmarshal(data, &frame); err != nil {
				return fmt.Errorf("decode SSE frame: %w", err)
			}
			if frame.V != protocol.Version {
				return fmt.Errorf("unsupported bridge frame version %d", frame.V)
			}
			if err := handler(frame); err != nil {
				return err
			}
			data = data[:0]
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("development bridge stream ended")
}

func (b *Bridge) doJSON(ctx context.Context, method, path string, body, target any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, b.baseURL+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+b.token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := b.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if target == nil || response.StatusCode == http.StatusNoContent {
			_, _ = io.Copy(io.Discard, response.Body)
			return nil
		}
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			return fmt.Errorf("decode dev bridge response: %w", err)
		}
		return nil
	}
	return decodeAPIError(response)
}

func decodeAPIError(response *http.Response) error {
	defer response.Body.Close()
	envelope := protocol.ErrorResponse{}
	_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&envelope)
	message := envelope.Error.Message
	if strings.TrimSpace(message) == "" {
		message = response.Status
	}
	return &APIError{
		Status: response.StatusCode, Code: envelope.Error.Code,
		Message: message, Retryable: envelope.Error.Retryable,
	}
}

func normalizeServerURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("dev bridge server URL is empty")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("parse dev bridge server URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("dev bridge server URL must use http or https")
	}
	if parsed.Host == "" {
		return "", errors.New("dev bridge server URL is missing a host")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("dev bridge server URL must not contain a path")
	}
	host := parsed.Hostname()
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		if !strings.EqualFold(host, "localhost") {
			return "", fmt.Errorf("dev bridge server URL must be loopback, got %q", host)
		}
	} else if !ip.IsLoopback() {
		return "", fmt.Errorf("dev bridge server URL must be loopback, got %q", host)
	}
	parsed.Path = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/"), nil
}
