package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/extension"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// Options is one script plugin start. Entry is the package source file;
// Manifest is the installer manifest the host approved.
type Options struct {
	PluginID       string
	Entry          string
	Manifest       []byte
	HostURL        string
	BootstrapToken string
	WorkDir        string
	DataDir        string
	Limits         pluginpkg.Limits
	Permissions    pluginpkg.Permissions
	Logger         *slog.Logger
	Engine         Engine
}

// Plugin is one live script plugin. It implements the extension client's
// Invoke, Tool and Config handlers and the Host interface used by the sandbox.
type Plugin struct {
	options  Options
	manifest protocol.Manifest
	program  Program
	logger   *slog.Logger

	mu      sync.RWMutex
	session *extension.Session
}

func New(options Options) (*Plugin, error) {
	if strings.TrimSpace(options.PluginID) == "" {
		return nil, errors.New("script plugin: plugin id is required")
	}
	if strings.TrimSpace(options.Entry) == "" {
		return nil, errors.New("script plugin: entry is required")
	}
	if len(options.Manifest) == 0 {
		return nil, errors.New("script plugin: approved manifest is required")
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(options.Manifest, &manifest); err != nil {
		return nil, fmt.Errorf("script plugin: decode manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	if manifest.ID != options.PluginID {
		return nil, fmt.Errorf("script plugin: manifest id %q does not match plugin id %q",
			manifest.ID, options.PluginID)
	}
	if manifest.Kind != protocol.KindPlugin {
		return nil, errors.New("script plugin: manifest must be a plugin manifest")
	}
	if strings.TrimSpace(options.HostURL) == "" || strings.TrimSpace(options.BootstrapToken) == "" {
		return nil, errors.New("script plugin: host URL and bootstrap token are required")
	}
	if options.Permissions.Storage && strings.TrimSpace(options.DataDir) == "" {
		return nil, errors.New("script plugin: storage permission needs a data directory")
	}
	source, err := os.ReadFile(options.Entry)
	if err != nil {
		return nil, fmt.Errorf("script plugin: read entry: %w", err)
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	engine := options.Engine
	if engine == nil {
		engine = DefaultEngine()
	}
	logger := options.Logger.With("plugin", options.PluginID)
	plugin := &Plugin{options: options, manifest: manifest, logger: logger}
	program, err := engine.Load(source, ProgramOptions{
		Host:        plugin,
		Limits:      options.Limits,
		Permissions: options.Permissions,
		Logger:      logger,
		DataDir:     options.DataDir,
		QueueDepth:  defaultQueueDepth,
	})
	if err != nil {
		return nil, err
	}
	plugin.program = program
	return plugin, nil
}

// Run registers the plugin with the host and serves commands until the stream
// ends. The runner does not spin on a dropped stream: it marks the instance
// exited and an administrator (or restart API) starts it again.
func (p *Plugin) Run(ctx context.Context) error {
	client, err := extension.New(extension.Config{
		BaseURL:        p.options.HostURL,
		BootstrapToken: p.options.BootstrapToken,
	})
	if err != nil {
		return err
	}
	session, err := client.Register(ctx, p.manifest)
	if err != nil {
		return fmt.Errorf("script plugin: register: %w", err)
	}
	p.setSession(session)
	defer func() {
		p.setSession(nil)
		unregisterCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = session.Unregister(unregisterCtx)
		cancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = p.program.Close(closeCtx)
		closeCancel()
	}()
	p.logger.Info("script plugin registered", "session", session.ID)

	err = session.Run(ctx, p)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (p *Plugin) setSession(session *extension.Session) {
	p.mu.Lock()
	p.session = session
	p.mu.Unlock()
}

func (p *Plugin) currentSession() *extension.Session {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.session
}

func (p *Plugin) Invoke(ctx context.Context,
	invocation protocol.Invocation) (protocol.InvocationResult, error) {
	return p.program.Invoke(ctx, invocation)
}

func (p *Plugin) CallTool(ctx context.Context, name string,
	arguments json.RawMessage) (protocol.ToolResult, error) {
	return p.program.CallTool(ctx, name, arguments)
}

func (p *Plugin) Config(ctx context.Context, settings json.RawMessage) error {
	return p.program.Configure(ctx, settings)
}

func (p *Plugin) Close(ctx context.Context) error {
	return p.program.Close(ctx)
}

func (p *Plugin) CallHost(ctx context.Context, capability string, payload any) (json.RawMessage, error) {
	session := p.currentSession()
	if session == nil {
		return nil, fmt.Errorf("%w: script plugin has no host session", channel.ErrUnavailable)
	}
	return session.CallHost(ctx, capability, payload)
}

func (p *Plugin) DownloadBlob(ctx context.Context, blobID string) ([]byte, string, error) {
	session := p.currentSession()
	if session == nil {
		return nil, "", fmt.Errorf("%w: script plugin has no host session", channel.ErrUnavailable)
	}
	return session.DownloadBlob(ctx, blobID)
}

func (p *Plugin) UploadBlob(ctx context.Context, mediaType string, data []byte) (string, error) {
	session := p.currentSession()
	if session == nil {
		return "", fmt.Errorf("%w: script plugin has no host session", channel.ErrUnavailable)
	}
	return session.UploadBlob(ctx, mediaType, data)
}

func (p *Plugin) Log(level, message string) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		p.logger.Debug(message)
	case "warn", "warning":
		p.logger.Warn(message)
	case "error":
		p.logger.Error(message)
	default:
		p.logger.Info(message)
	}
}
