// Package extension is the adapter/plugin side of the RelayBot extension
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

	"relaybot/channel"
	"relaybot/channel/protocol"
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
	manifest  protocol.Manifest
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
		manifest:  manifest,
	}, nil
}

// Handler is optional and type-asserted by Run: implement any of SendHandler,
// RecallHandler, ManageHandler or ConfigHandler for the frames the adapter can
// handle. An unimplemented frame gets an "unsupported" result.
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
		payload, handleErr := s.handle(runCtx, handler, frame)
		result := buildResult(frame.ID, payload, handleErr)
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
	default:
		return protocol.ResultPayload{}, fmt.Errorf("%w: frame %q", channel.ErrUnsupported, frame.Type)
	}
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

// SubmitEvents posts a batch. The host de-duplicates by event id, so callers
// may retry after a 429 or a network failure.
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
		return err
	}
	defer response.Body.Close()
	return checkResponse(response, "submit events")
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
