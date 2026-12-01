package devbridge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/golemwx/sdk/message"

	"relaybot/adapters/golemplugin/hostcap"
	"relaybot/internal/channelops"
	"relaybot/internal/store"
)

// HostCallsAdapter routes development-host message sends through the same
// hostcap implementation used by local plugin processes.
type HostCallsAdapter struct {
	Store   *store.Store
	Backend channelops.Backend
	Router  hostcap.CapabilityRouter
	Quotes  *channelops.QuoteGate
	Logger  *slog.Logger
}

// NewHostCalls builds the adapter consumed by Registry.
func NewHostCalls(st *store.Store, backend channelops.Backend, router hostcap.CapabilityRouter, quotes *channelops.QuoteGate, logger *slog.Logger) *HostCallsAdapter {
	return &HostCallsAdapter{Store: st, Backend: backend, Router: router, Quotes: quotes, Logger: logger}
}

// SendText implements HostCalls.
func (h *HostCallsAdapter) SendText(ctx context.Context, pluginID, target, text string, mentions []string) (*message.SendResult, error) {
	host := hostcap.New(hostcap.Options{
		PluginID: pluginID,
		Store:    h.Store,
		Backend:  h.Backend,
		Router:   h.Router,
		Logger:   h.Logger,
		Quotes:   h.Quotes})
	return host.Messages.SendText(ctx, target, text, mentions)
}

// SendMedia implements HostCalls.
func (h *HostCallsAdapter) SendMedia(ctx context.Context, pluginID, target string, data []byte, name string) (*message.SendResult, error) {
	host := hostcap.New(hostcap.Options{
		PluginID: pluginID,
		Store:    h.Store,
		Backend:  h.Backend,
		Router:   h.Router,
		Logger:   h.Logger,
	})
	return host.Messages.SendMedia(ctx, target, message.Upload{
		Type:   message.TypeImage,
		Name:   name,
		Size:   int64(len(data)),
		Reader: bytes.NewReader(data),
	})
}

// Download implements HostCalls by using the production host path, including
// Core's CDN decryption for WeChat 4.x file ids.
func (h *HostCallsAdapter) Download(ctx context.Context, pluginID string, source *message.Message) ([]byte, string, error) {
	if source == nil {
		return nil, "", errors.New("message is nil")
	}
	host := hostcap.New(hostcap.Options{
		PluginID: pluginID,
		Store:    h.Store,
		Backend:  h.Backend,
		Router:   h.Router,
		Logger:   h.Logger,
	})
	reader, err := host.Messages.Download(ctx, *source)
	if err != nil {
		return nil, "", err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxMediaBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", errors.New("downloaded image is empty")
	}
	if len(data) > maxMediaBytes {
		return nil, "", errors.New("downloaded image is too large")
	}
	return data, http.DetectContentType(data), nil
}
