// Package extension is the adapter side of the RelayBot extension
// protocol. It registers a manifest with the host, keeps an SSE command stream
// open, and posts events and results back.
//
// The host never dials an extension, so this client works behind NAT and from
// a developer machine exactly as it does for a local subprocess.
package extension

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

type Config struct {
	BaseURL        string
	BootstrapToken string
	HTTPClient     *http.Client
	// StreamClient is used for the long-lived SSE request. Its timeout must be
	// zero; a short timeout would break the stream every few seconds.
	StreamClient *http.Client
}

type Client struct {
	baseURL string
	token   string
	http    *http.Client
	stream  *http.Client
}

func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, errors.New("extension: host base URL is required")
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	if strings.TrimSpace(cfg.BootstrapToken) == "" {
		return nil, errors.New("extension: bootstrap token is required")
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	streamClient := cfg.StreamClient
	if streamClient == nil {
		streamClient = &http.Client{}
	}
	return &Client{baseURL: base, token: cfg.BootstrapToken, http: httpClient, stream: streamClient}, nil
}

// Session is the credential and advertised limits returned by Register.
type Session struct {
	client    *Client
	ID        string
	Token     string
	Heartbeat time.Duration
	Limits    protocol.Limits
	features  []string
	manifest  protocol.Manifest
}

// Features returns the optional capabilities the host advertised at
// registration. Older hosts return nil.
func (s *Session) Features() []string {
	return append([]string(nil), s.features...)
}

// HasFeature reports whether the host advertised one optional capability. A
// plugin must not use manifest pages or UpdatePages without
// protocol.FeaturePagesV1.
func (s *Session) HasFeature(name string) bool {
	for _, feature := range s.features {
		if feature == name {
			return true
		}
	}
	return false
}

func (c *Client) Register(ctx context.Context, manifest protocol.Manifest) (*Session, error) {
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/register", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusUpgradeRequired {
		return nil, fmt.Errorf("extension: host rejected %s: %s", protocol.Version, strings.TrimSpace(string(data)))
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("extension: register failed: HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	var registered protocol.RegisterResponse
	if err := json.Unmarshal(data, &registered); err != nil {
		return nil, fmt.Errorf("extension: decode register response: %w", err)
	}
	if registered.Protocol != protocol.Version {
		return nil, fmt.Errorf("extension: host speaks %q, want %q", registered.Protocol, protocol.Version)
	}
	if registered.SessionID == "" || registered.Token == "" {
		return nil, errors.New("extension: register response has no session")
	}
	heartbeat := time.Duration(registered.HeartbeatSeconds) * time.Second
	if heartbeat <= 0 {
		heartbeat = 15 * time.Second
	}
	return &Session{
		client:    c,
		ID:        registered.SessionID,
		Token:     registered.Token,
		Heartbeat: heartbeat,
		Limits:    registered.Limits,
		features:  append([]string(nil), registered.Features...),
		manifest:  manifest,
	}, nil
}

// Handler is optional and type-asserted by Run: implement any of SendHandler,
// RecallHandler, ManageHandler, ConfigHandler or the login handlers for the
// frames the adapter can handle. An unimplemented frame gets an "unsupported"
// result.
type Handler any

type SendHandler interface {
	Send(context.Context, channel.ChannelID, channel.Outbound) (channel.Receipt, error)
}

type RecallHandler interface {
	Recall(context.Context, channel.RecallRequest) error
}

type ManageHandler interface {
	Manage(context.Context, channel.ManageRequest) (channel.ManageResult, error)
}

type ConfigHandler interface {
	Config(context.Context, json.RawMessage) error
}

// LoginStartHandler answers a login.start command. The adapter owns the login
// flow; the host only renders and forwards the QR code.
type LoginStartHandler interface {
	StartLogin(context.Context, string, bool) (protocol.LoginQR, error)
}

// LoginSubmitHandler answers login.submit. The password exists only for the
// duration of the call and must never be logged or stored by the adapter.
type LoginSubmitHandler interface {
	SubmitLogin(context.Context, string, string, string) (protocol.LoginStatus, error)
}

// LoginCancelHandler answers login.cancel.
type LoginCancelHandler interface {
	CancelLogin(context.Context, string) (protocol.LoginStatus, error)
}

// InvokeHandler receives dispatch views. A plugin implements this to handle its
// trigger and observer deliveries. The optional reply is validated and sent by
// the host, not by the plugin.
type InvokeHandler interface {
	Invoke(context.Context, protocol.Invocation) (protocol.InvocationResult, error)
}

// ToolHandler executes one tool declared in the plugin manifest.
type ToolHandler interface {
	CallTool(context.Context, string, json.RawMessage) (protocol.ToolResult, error)
}

// Run opens the SSE command stream and serves commands until the context ends,
// the host closes the stream, a shutdown frame arrives, or heartbeats fail.
func (s *Session) Run(ctx context.Context, handler Handler) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	heartbeatErr := make(chan error, 1)
	go s.heartbeatLoop(runCtx, cancel, heartbeatErr)

	request, err := http.NewRequestWithContext(runCtx, http.MethodGet, s.url("/commands"), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+s.Token)
	request.Header.Set("Accept", "text/event-stream")
	response, err := s.client.stream.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 32<<10))
		return fmt.Errorf("extension: command stream failed: HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var frame protocol.Frame
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			return fmt.Errorf("extension: decode command frame: %w", err)
		}
		if frame.Type == protocol.FrameShutdown {
			return nil
		}
		var result protocol.Frame
		if isLoginFrame(frame.Type) {
			result = s.handleLogin(runCtx, handler, frame)
		} else {
			payload, handleErr := s.handle(runCtx, handler, frame)
			result = buildResult(frame.ID, payload, handleErr)
		}
		if err := s.postResult(runCtx, result); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		select {
		case heartbeat := <-heartbeatErr:
			return heartbeat
		default:
		}
		return err
	}
	select {
	case heartbeat := <-heartbeatErr:
		return heartbeat
	case <-runCtx.Done():
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	default:
		return nil
	}
}

func (s *Session) handle(ctx context.Context, handler Handler, frame protocol.Frame) (protocol.ResultPayload, error) {
	switch frame.Type {
	case protocol.FrameSend:
		var command protocol.SendCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.ResultPayload{}, err
		}
		sender, ok := handler.(SendHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: send", channel.ErrUnsupported)
		}
		outbound, err := protocol.OutboundFromWire(command.Outbound)
		if err != nil {
			return protocol.ResultPayload{}, err
		}
		receipt, err := sender.Send(ctx, channel.ChannelID(command.ChannelID), outbound)
		if err != nil {
			return protocol.ResultPayload{}, err
		}
		wire := protocol.ReceiptToWire(receipt)
		return protocol.ResultPayload{Receipt: &wire}, nil
	case protocol.FrameRecall:
		var request protocol.RecallRequest
		if err := frame.DecodePayload(&request); err != nil {
			return protocol.ResultPayload{}, err
		}
		recaller, ok := handler.(RecallHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: recall", channel.ErrUnsupported)
		}
		return protocol.ResultPayload{}, recaller.Recall(ctx, protocol.RecallFromWire(request))
	case protocol.FrameManage:
		var command protocol.ManageCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.ResultPayload{}, err
		}
		manager, ok := handler.(ManageHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: manage", channel.ErrUnsupported)
		}
		result, err := manager.Manage(ctx, protocol.ManageFromWire(command.Request))
		if err != nil {
			return protocol.ResultPayload{}, err
		}
		wire := protocol.ManageResultToWire(result)
		return protocol.ResultPayload{Manage: &wire}, nil
	case protocol.FrameConfig:
		var command protocol.ConfigCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.ResultPayload{}, err
		}
		configurer, ok := handler.(ConfigHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: config", channel.ErrUnsupported)
		}
		return protocol.ResultPayload{}, configurer.Config(ctx, command.Settings)
	case protocol.FrameInvoke:
		var invocation protocol.Invocation
		if err := frame.DecodePayload(&invocation); err != nil {
			return protocol.ResultPayload{}, err
		}
		invoker, ok := handler.(InvokeHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: invoke", channel.ErrUnsupported)
		}
		result, err := invoker.Invoke(ctx, invocation)
		if err != nil {
			return protocol.ResultPayload{}, err
		}
		return protocol.ResultPayload{Reply: result.Reply, Data: result.Data}, nil
	case protocol.FrameToolCall:
		var command protocol.ToolCallCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.ResultPayload{}, err
		}
		tool, ok := handler.(ToolHandler)
		if !ok {
			return protocol.ResultPayload{}, fmt.Errorf("%w: tool %q", channel.ErrUnsupported, command.Name)
		}
		result, err := tool.CallTool(ctx, command.Name, command.Arguments)
		if err != nil {
			return protocol.ResultPayload{}, err
		}
		return protocol.ResultPayload{Content: result.Content, Structured: result.Structured}, nil
	default:
		return protocol.ResultPayload{}, fmt.Errorf("%w: frame %q", channel.ErrUnsupported, frame.Type)
	}
}

func isLoginFrame(frameType protocol.FrameType) bool {
	switch frameType {
	case protocol.FrameLoginStart, protocol.FrameLoginSubmit, protocol.FrameLoginCancel:
		return true
	}
	return false
}

// handleLogin answers the three login commands with the frame types the host's
// login path expects. A generic result frame would be rejected by the host,
// because login.qr and login.status are specific result types.
func (s *Session) handleLogin(ctx context.Context, handler Handler, frame protocol.Frame) protocol.Frame {
	switch frame.Type {
	case protocol.FrameLoginStart:
		var command protocol.LoginStartCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		login, ok := handler.(LoginStartHandler)
		if !ok {
			return protocol.NewErrorResultFrame(frame.ID,
				fmt.Errorf("%w: login.start", channel.ErrUnsupported))
		}
		qr, err := login.StartLogin(ctx, command.ChannelID, command.Refresh)
		if err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		if qr.ChannelID == "" {
			qr.ChannelID = command.ChannelID
		}
		if qr.ChannelID != command.ChannelID {
			return protocol.NewErrorResultFrame(frame.ID,
				fmt.Errorf("%w: login answer is for channel %q", channel.ErrInvalid, qr.ChannelID))
		}
		result, err := protocol.NewLoginQRResultFrame(frame.ID, qr)
		if err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		return result
	case protocol.FrameLoginSubmit:
		var command protocol.LoginSubmitCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		login, ok := handler.(LoginSubmitHandler)
		if !ok {
			return protocol.NewErrorResultFrame(frame.ID,
				fmt.Errorf("%w: login.submit", channel.ErrUnsupported))
		}
		status, err := login.SubmitLogin(ctx, command.ChannelID, command.Username, command.Password)
		if err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		return loginStatusFrame(frame.ID, command.ChannelID, status)
	case protocol.FrameLoginCancel:
		var command protocol.LoginCancelCommand
		if err := frame.DecodePayload(&command); err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		login, ok := handler.(LoginCancelHandler)
		if !ok {
			return protocol.NewErrorResultFrame(frame.ID,
				fmt.Errorf("%w: login.cancel", channel.ErrUnsupported))
		}
		status, err := login.CancelLogin(ctx, command.ChannelID)
		if err != nil {
			return protocol.NewErrorResultFrame(frame.ID, err)
		}
		return loginStatusFrame(frame.ID, command.ChannelID, status)
	default:
		return protocol.NewErrorResultFrame(frame.ID,
			fmt.Errorf("%w: login frame %q", channel.ErrUnsupported, frame.Type))
	}
}

func loginStatusFrame(commandID, channelID string, status protocol.LoginStatus) protocol.Frame {
	if status.ChannelID == "" {
		status.ChannelID = channelID
	}
	if status.ChannelID != channelID {
		return protocol.NewErrorResultFrame(commandID,
			fmt.Errorf("%w: login answer is for channel %q", channel.ErrInvalid, status.ChannelID))
	}
	if status.Status == "" {
		return protocol.NewErrorResultFrame(commandID,
			fmt.Errorf("%w: login answer has no status", channel.ErrInvalid))
	}
	result, err := protocol.NewLoginStatusResultFrame(commandID, status)
	if err != nil {
		return protocol.NewErrorResultFrame(commandID, err)
	}
	return result
}

func buildResult(commandID string, payload protocol.ResultPayload, err error) protocol.Frame {
	if err != nil {
		return protocol.NewErrorResultFrame(commandID, err)
	}
	frame, marshalErr := protocol.NewResultFrame(commandID, payload)
	if marshalErr != nil {
		return protocol.NewErrorResultFrame(commandID, marshalErr)
	}
	return frame
}

// SubmitEvents posts a batch. The host de-duplicates by (adapterId, event.id),
// so callers may retry the whole batch after a 429 or a network failure.
//
// A 429 means the batch is unconfirmed, not that nothing was stored: the host
// validates event by event and may have accepted a prefix. Retry failures come
// back as *RetryableError: errors.Is matches channel.ErrRateLimited for 429 and
// channel.ErrUnavailable for 5xx and transport failures, and the type carries
// the server's Retry-After hint.
func (s *Session) SubmitEvents(ctx context.Context, events []channel.Event) error {
	wire := make([]protocol.Event, 0, len(events))
	for _, event := range events {
		wire = append(wire, protocol.EventToWire(event))
	}
	body, err := json.Marshal(protocol.EventBatch{Events: wire})
	if err != nil {
		return err
	}
	response, err := s.doJSON(ctx, http.MethodPost, s.url("/events"), body, s.client.http)
	if err != nil {
		return retryableTransport(ctx, "submit events", err)
	}
	defer response.Body.Close()
	return checkEventResponse(response, "submit events", time.Now())
}

// Pages API errors. A plugin can tell them apart with errors.Is; an invalid
// batch also carries the per-entry reasons through *PagesRejectedError.
var (
	// ErrPagesUnsupported means this host does not accept pages (no pages.v1
	// feature, or the endpoint is not mounted). Keep the pages to yourself.
	ErrPagesUnsupported = errors.New("extension: host does not support plugin pages")
	// ErrPagesRateLimited means the host's 30-per-hour budget is exhausted.
	ErrPagesRateLimited = errors.New("extension: plugin pages update rate limited")
	// ErrPagesUnauthorized means the session token is no longer valid.
	ErrPagesUnauthorized = errors.New("extension: plugin pages session is invalid")
	// ErrPagesInvalid means the batch was rejected as a whole.
	ErrPagesInvalid = errors.New("extension: plugin pages rejected")
)

// PagesRejectedError is the 400 answer of POST /v1/pages.
type PagesRejectedError struct {
	Rejected []protocol.PageRejection
}

func (e *PagesRejectedError) Error() string {
	const limit = 4
	parts := make([]string, 0, limit)
	for index, rejection := range e.Rejected {
		if index == limit {
			parts = append(parts, "…")
			break
		}
		parts = append(parts, fmt.Sprintf("#%d %s: %s", rejection.Index, rejection.ID, rejection.Reason))
	}
	if len(parts) == 0 {
		return ErrPagesInvalid.Error()
	}
	return ErrPagesInvalid.Error() + ": " + strings.Join(parts, "; ")
}

// Unwrap makes errors.Is(err, ErrPagesInvalid) true.
func (e *PagesRejectedError) Unwrap() error { return ErrPagesInvalid }

// UpdatePages replaces this plugin's whole page table through POST /v1/pages.
// The returned list is what the host accepted. A host without pages.v1 yields
// ErrPagesUnsupported without a request.
func (s *Session) UpdatePages(ctx context.Context, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
	if !s.HasFeature(protocol.FeaturePagesV1) {
		return nil, ErrPagesUnsupported
	}
	if pages == nil {
		pages = []protocol.PageDescriptor{}
	}
	body, err := json.Marshal(protocol.PagesUpdate{Pages: pages})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.client.baseURL+"/v1/pages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+s.Token)
	response, err := s.client.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrPagesUnauthorized
	case http.StatusTooManyRequests:
		return nil, ErrPagesRateLimited
	case http.StatusBadRequest:
		var rejected protocol.PagesUpdateError
		if decodeErr := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&rejected); decodeErr == nil &&
			len(rejected.Rejected) > 0 {
			return nil, &PagesRejectedError{Rejected: rejected.Rejected}
		}
		return nil, ErrPagesInvalid
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return nil, ErrPagesUnsupported
	default:
		return nil, checkResponse(response, "update pages")
	}
	var ack protocol.PagesUpdateResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&ack); err != nil {
		return nil, fmt.Errorf("extension: decode pages acknowledgement: %w", err)
	}
	return ack.Pages, nil
}

// CallHost invokes one v1 host service. The host enforces plugin permissions;
// a denied call returns the wire permission error.
func (s *Session) CallHost(ctx context.Context, capability string, payload any) (json.RawMessage, error) {
	body, err := json.Marshal(protocol.Call{Capability: capability, Payload: mustJSON(payload)})
	if err != nil {
		return nil, err
	}
	response, err := s.doJSON(ctx, http.MethodPost, s.url("/calls"), body, s.client.http)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, checkResponse(response, "call host service")
	}
	var result protocol.CallResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("extension: decode host call: %w", err)
	}
	if !result.OK {
		if result.Error != nil {
			return nil, result.Error.AsError()
		}
		return nil, errors.New("extension: host call failed")
	}
	return result.Payload, nil
}

func mustJSON(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}

func (s *Session) UploadBlob(ctx context.Context, mediaType string, data []byte) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/blobs"), bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", mediaType)
	request.Header.Set("Authorization", "Bearer "+s.Token)
	response, err := s.client.http.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if err := checkResponse(response, "upload blob"); err != nil {
		return "", err
	}
	var result struct {
		BlobID string `json:"blobId"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.BlobID == "" {
		return "", errors.New("extension: host returned no blob id")
	}
	return result.BlobID, nil
}

func (s *Session) DownloadBlob(ctx context.Context, blobID string) ([]byte, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url("/blobs/"+blobID), nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Authorization", "Bearer "+s.Token)
	response, err := s.client.http.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if err := checkResponse(response, "download blob"); err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 256<<20))
	if err != nil {
		return nil, "", err
	}
	return data, response.Header.Get("Content-Type"), nil
}

// Unregister ends the session on the host. It is the normal shutdown path:
// the host removes the adapter's channels immediately instead of waiting for
// the heartbeat deadline. The call uses its own context because callers often
// invoke it after their run context has already been cancelled.
func (s *Session) Unregister(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.url(""), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+s.Token)
	response, err := s.client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return checkResponse(response, "unregister session")
}

func (s *Session) heartbeatLoop(ctx context.Context, cancel context.CancelFunc, failures chan<- error) {
	ticker := time.NewTicker(s.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/heartbeat"), nil)
			if err == nil {
				request.Header.Set("Authorization", "Bearer "+s.Token)
				response, reqErr := s.client.http.Do(request)
				if reqErr == nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
					response.Body.Close()
					if response.StatusCode < 200 || response.StatusCode >= 300 {
						err = fmt.Errorf("extension: heartbeat failed: HTTP %d", response.StatusCode)
					}
				} else {
					err = reqErr
				}
			}
			if err != nil {
				select {
				case failures <- err:
				default:
				}
				cancel()
				return
			}
		}
	}
}

func (s *Session) postResult(ctx context.Context, frame protocol.Frame) error {
	body, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	response, err := s.doJSON(ctx, http.MethodPost, s.url("/results"), body, s.client.http)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return checkResponse(response, "post result")
}

func (s *Session) doJSON(ctx context.Context, method, url string, body []byte, client *http.Client) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+s.Token)
	return client.Do(request)
}

func (s *Session) url(suffix string) string {
	return s.client.baseURL + "/v1/sessions/" + s.ID + suffix
}

func checkResponse(response *http.Response, action string) error {
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 32<<10))
	return fmt.Errorf("extension: %s failed: HTTP %d: %s", action, response.StatusCode, strings.TrimSpace(string(body)))
}
