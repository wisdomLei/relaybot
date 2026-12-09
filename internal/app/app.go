// Package app is the reusable composition root for the host and for the plugin
// runner. The cmd packages stay thin so future entry points (a desktop shell or
// tray) can start the same host without duplicating startup and shutdown.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wisdomLei/relaybot/internal/adapterruntime"
	"github.com/wisdomLei/relaybot/internal/blobsign"
	"github.com/wisdomLei/relaybot/internal/blobstore"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/ctl"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/engine"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/logging"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/pluginruntime"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/internal/web"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// RunHost starts the message engine, the extension protocol and the admin
// panel, and blocks until ctx is cancelled, SIGINT/SIGTERM arrives, or a
// component fails. It owns graceful shutdown of every component.
//
// Go: 长函数在这里是刻意的——它展示整个进程的启动顺序和依赖关系；具体逻辑都
// 在各自包里，不是把业务塞进组装根。
func RunHost(parent context.Context, cfg config.Config) error {
	if parent == nil {
		parent = context.Background()
	}
	logger, closeLog, err := logging.New(cfg.LogDir)
	if err != nil {
		return err
	}
	defer func() { _ = closeLog() }()
	slog.SetDefault(logger)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	// Media lives beside the database. Adapters stage inbound bytes here; the
	// engine promotes staging entries before persisting a message. Zero limits
	// mean the media directory is not quota-bound: original audio is kept long
	// term and there is no eviction path.
	blobs, err := blobstore.New(filepath.Join(cfg.DataDir, "media"), 0, 0)
	if err != nil {
		return err
	}

	// One process-lifetime HMAC key signs plugin download URLs. The plugin
	// runtime signs and the extension server verifies with the same value;
	// restarting the host invalidates outstanding short-lived URLs.
	blobKey, err := blobsign.GenerateKey()
	if err != nil {
		return err
	}
	blobSigner, err := blobsign.NewSigner(blobKey, blobsign.DefaultTTL)
	if err != nil {
		return err
	}

	// Go: signal.NotifyContext 把“收到 Ctrl+C / SIGTERM”变成一个普通的 context
	// 取消事件。后面的 goroutine 只需要监听 ctx.Done()，不必各自注册信号处理器；
	// defer stop() 是为了释放信号监听的内部资源。
	signalCtx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()

	// The trigram index for text search is derived data. New databases and
	// finished ones are ready immediately; an upgraded database backfills in the
	// background while queries keep using the LIKE fallback.
	st.StartFTSBackfill(ctx)
	// Page links survive a restart for display, but no plugin has registered in
	// this process yet, so every stored page starts unavailable.
	if err := st.MarkAllPluginPagesUnavailable(ctx); err != nil {
		logger.Warn("mark plugin pages unavailable at startup", "error", err)
	}

	// The host binds the panel listener itself so it knows the actual address
	// (particularly in "auto" mode) and can publish it in runtime.json.
	listener, err := cfg.Listen()
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	listenAddr := listener.Addr().String()

	// The host installs no channels of its own. Adapters register over the
	// extension protocol after the host starts listening; until then the
	// engine stays silent and /readyz has no channel to report.
	messageEngine := engine.New(cfg, st, logger)
	messageEngine.SetBlobStore(blobs)
	// The hub starts empty and accepts adapters at runtime. Every channel is an
	// extension adapter that registers over the extension protocol after the
	// host starts listening.
	hub, hubErr := channelhub.New()
	if hubErr != nil {
		return hubErr
	}
	messageEngine.SetChannelHub(hub)
	channelStatus := channelstatus.New()
	messageEngine.SetChannelStatus(channelStatus)
	triggerTable := dispatch.NewTable()
	messageEngine.SetTriggerTable(triggerTable)
	plugins := pluginruntime.New(st, triggerTable, hub, channelStatus, blobs, blobSigner, cfg.DataDir, logger)
	plugins.SetCrossPluginDeny(cfg.CrossPluginDeny)
	messageEngine.SetPluginDispatcher(plugins.Deliver)
	messageEngine.SetRecallDispatcher(plugins.DeliverRecall)
	messageEngine.SetBotCommandHandler(plugins.HandleBotCommand)

	// The extension protocol always runs and is mounted on the panel listener
	// at /v1, so one port serves both. RELAYBOT_EXT_LISTEN is an optional extra
	// listener for deployments that still want a separate extension port.
	var extServer *extserver.Server
	var extHTTP *http.Server
	var extDone chan error
	token := strings.TrimSpace(os.Getenv("RELAYBOT_EXT_TOKEN"))
	if token == "" {
		token, err = extserver.EnsureBootstrapToken(cfg.ExtTokenPath)
		if err != nil {
			return err
		}
	} else if err := extserver.WriteBootstrapToken(cfg.ExtTokenPath, token); err != nil {
		// Adapters receive only the token file path, never the value, so an
		// environment-provided token still has to exist on disk.
		return err
	}
	extServer, err = extserver.New(extserver.Config{
		BootstrapToken:  token,
		Logger:          logger,
		RemoteAllowlist: cfg.ExtRemoteAllowlist,
		MaxBlobBytes:    0,
		MaxBlobTotal:    0,
		Blobs:           blobs,
		BlobSigner:      blobSigner,
		Events:          extensionEventSink{engine: messageEngine},
		OnChannel: func(sender channelhub.Sender, account channel.Account) {
			if err := hub.Register(sender); err != nil {
				logger.Warn("register extension channel", "error", err, "channel", sender.ID())
				return
			}
			if account.ID != "" {
				channelStatus.SetAccount(sender.ID(), account)
			}
			logger.Info("extension channel registered", "channel", sender.ID())
		},
		OnChannelRemoved: func(sender channelhub.Sender) {
			hub.Unregister(sender)
			if _, stillRegistered := hub.Lookup(sender.ID()); !stillRegistered {
				channelStatus.Forget(sender.ID())
			}
			logger.Info("extension channel removed", "channel", sender.ID())
		},
		AcceptPlugin:      plugins.AcceptPlugin,
		AcceptPluginStart: plugins.AcceptPluginStart,
		OnPlugin:          plugins.PluginRegistered,
		OnPluginRemoved:   plugins.PluginRemoved,
		Calls:             plugins.Call,
		Pages:             plugins.UpdatePages,
		SelfPageAddresses: selfPageAddresses(cfg, listenAddr),
	})
	if err != nil {
		return err
	}
	if cfg.ExtListenAddr != "" {
		listener, listenErr := net.Listen("tcp", cfg.ExtListenAddr)
		if listenErr != nil {
			return listenErr
		}
		extHTTP = &http.Server{
			Handler:           extServer.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		extDone = make(chan error, 1)
		go func() { extDone <- extHTTP.Serve(listener) }()
		logger.Info("extension protocol listener enabled",
			"addr", listener.Addr().String(), "token_file", cfg.ExtTokenPath)
	}

	panel, err := web.New(cfg, st, logger)
	if err != nil {
		return err
	}
	// `relaybot ctl` authenticates with its own loopback token rather than the
	// panel session. A failure here only disables /ctl (the whole group then
	// answers 404); the panel and the extension protocol keep working. The
	// token value itself is never logged.
	if ctlToken, ctlErr := ctl.EnsureToken(cfg.CTLTokenPath); ctlErr != nil {
		logger.Warn("local control token unavailable; relaybot ctl is disabled", "error", ctlErr)
	} else {
		panel.SetCtlToken(ctlToken)
	}
	panel.SetChannelStatus(channelStatus)
	panel.SetExtensionHandler(extServer.Handler())
	panel.SetMediaStore(blobs)
	panel.SetShutdownCallback(cancel)
	panel.SetAdapterSource(func() []web.AdapterProcessView {
		sessions := extServer.Sessions()
		views := make([]web.AdapterProcessView, 0, len(sessions))
		for _, session := range sessions {
			if session.Kind != protocol.KindAdapter {
				continue
			}
			view := web.AdapterProcessView{
				ID: session.ExtensionID, DisplayName: session.DisplayName,
				Version: session.Version, Remote: session.Remote, Since: session.Since,
				Services: extensionServices(session.Services),
			}
			for _, descriptor := range session.Channels {
				view.Channels = append(view.Channels, web.AdapterChannelView{
					ID: descriptor.ID, Name: descriptor.Name,
					AccountID: descriptor.AccountID, AccountName: descriptor.AccountName,
					LoginModes: descriptor.LoginMethods,
				})
			}
			views = append(views, view)
		}
		return views
	})
	panel.SetLoginCommands(web.LoginCommands{
		Start: func(ctx context.Context, channelID string, refresh bool) (web.LoginResult, error) {
			result, err := extServer.StartLogin(ctx, channelID, refresh)
			return web.LoginResult{
				Status: result.Status, Reason: result.Reason,
				QRDataURL: result.QRDataURL, ExpiresAt: result.ExpiresAt,
			}, err
		},
		Submit: func(ctx context.Context, channelID, username, password string) (web.LoginResult, error) {
			result, err := extServer.SubmitLogin(ctx, channelID, username, password)
			return web.LoginResult{
				Status: result.Status, Reason: result.Reason,
				QRDataURL: result.QRDataURL, ExpiresAt: result.ExpiresAt,
			}, err
		},
		Cancel: func(ctx context.Context, channelID string) (web.LoginResult, error) {
			result, err := extServer.CancelLogin(ctx, channelID)
			return web.LoginResult{
				Status: result.Status, Reason: result.Reason,
				QRDataURL: result.QRDataURL, ExpiresAt: result.ExpiresAt,
			}, err
		},
	})
	panel.SetPluginSource(func() []web.PluginView {
		snapshots := plugins.Snapshots()
		views := make([]web.PluginView, 0, len(snapshots))
		for _, snapshot := range snapshots {
			view := web.PluginView{
				ID: snapshot.ID, DisplayName: snapshot.DisplayName,
				Version: snapshot.Version, Trigger: snapshot.Trigger,
				Events: snapshot.Events, Observers: snapshot.Observers,
				AccessMode:  snapshot.AccessMode,
				HasSettings: len(snapshot.SettingsSchema) > 0,
				Services:    extensionServices(snapshot.Services),
				Since:       snapshot.Since,
			}
			view.SettingsSchema = snapshot.SettingsSchema
			for _, tool := range snapshot.Tools {
				view.Tools = append(view.Tools, web.ToolView{
					Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema,
				})
			}
			views = append(views, view)
		}
		return views
	})
	// Settings saved in the panel reach the live plugin session through the
	// runtime, which owns the session registry.
	panel.SetSettingsPusher(plugins.PushConfig)
	panel.SetPluginUninstaller(plugins.UninstallPlugin)
	hostURL := cfg.PublicBaseURL
	if hostURL == "" {
		hostURL = "http://" + listenAddr
	}
	runnerClient := pluginrunner.NewClient(cfg.PluginRunnerURL, cfg.PluginRunnerToken)
	plugins.SetInstaller(cfg.PluginPackagesDir, runnerClient, hostURL, extServer.IssueStartToken)
	panel.SetPluginController(pluginControl{runtime: plugins})
	// POST /api/plugins/{id}/tools/{name}/invoke: administrators can exercise a
	// plugin tool without a chat message. The runtime keeps schema validation
	// and the tool.call audit; this adapter only supplies its live state.
	panel.SetToolInvoker(adminToolInvoker{runtime: plugins, store: st})

	// Adapters share the same local runner and package root, but have their own
	// install records, private data directory and registration environment.
	adapters := adapterruntime.New(st, logger)
	adapters.SetHostRuntime(listenAddr, cfg.ExtTokenPath)
	adapters.SetSessionLookup(extServer.ExtensionSession)
	adapters.SetInstaller(cfg.AdapterPackagesDir, cfg.AdapterDataDir, runnerClient, hostURL)
	panel.SetAdapterController(adapterControl{runtime: adapters})

	// Publish runtime info once every component is ready and the listener is
	// bound, but before the panel starts accepting requests. setup_required is
	// true until an administrator exists. It carries no secret; the setup token
	// itself stays in setup-token.txt.
	_, adminFound, err := st.GetAdmin(ctx)
	if err != nil {
		return fmt.Errorf("read admin state: %w", err)
	}
	runtimePath := filepath.Join(cfg.DataDir, "runtime.json")
	runtimeWritten := false
	if err := writeRuntimeInfo(runtimePath, runtimeInfo{
		PID:           os.Getpid(),
		Listen:        listenAddr,
		StartedAt:     time.Now().UTC(),
		SetupRequired: !adminFound,
	}); err != nil {
		logger.Warn("write runtime info", "error", err, "path", runtimePath)
	} else {
		runtimeWritten = true
	}
	defer func() {
		if runtimeWritten {
			if err := os.Remove(runtimePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				logger.Warn("remove runtime info", "error", err, "path", runtimePath)
			}
		}
	}()

	serverDone := make(chan error, 1)
	go func() { serverDone <- panel.Serve(ctx, listener) }()
	go func() {
		// Give the listener a moment to come up: an autostart plugin registers
		// as soon as it starts, and a refused connection would make it exit.
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		adapters.StartAutostart(ctx)
		plugins.StartAutostart(ctx)
	}()

	go cleanupSessions(ctx, st, logger)

	logger.Info("relaybot started",
		"listen", listenAddr,
		"data_dir", cfg.DataDir,
		"config", cfg.ConfigPath,
		"setup_required", !adminFound,
	)
	if !adminFound {
		// Linux and headless installs have no desktop wizard to open the page.
		// Print the URL and token file path, never the token itself: service
		// managers capture stdout/stderr into their journal.
		logger.Info("first-run setup is required",
			"setup_url", "http://"+listenAddr+"/setup",
			"setup_token_file", cfg.SetupTokenPath,
		)
	}

	// Go: select 会在多个 channel 中挑第一个就绪的。这里任何一个组件异常退出都会
	// cancel 整个 ctx，让其余组件一起走关停流程；<-ctx.Done() 表示是用户/系统主动
	// 要求退出，不是故障。
	select {
	case <-ctx.Done():
	case err := <-extDone:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("extension host stopped", "error", err)
		}
		cancel()
	case err := <-serverDone:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("admin panel stopped", "error", err)
		}
		cancel()
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer shutdownCancel()
	if extHTTP != nil {
		if err := extHTTP.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			logger.Warn("stop extension host", "error", err)
		}
	}
	if extServer != nil {
		_ = extServer.Close()
	}
	logger.Info("relaybot stopped")
	return nil
}

// extensionServices maps manifest services to panel links. A service without a
// title shows its id; the URL is validated by the protocol package.
func extensionServices(services []protocol.ServiceDescriptor) []web.ServiceView {
	views := make([]web.ServiceView, 0, len(services))
	for _, service := range services {
		name := strings.TrimSpace(service.Title)
		if name == "" {
			name = service.ID
		}
		views = append(views, web.ServiceView{Name: name, URL: service.URL})
	}
	return views
}

// selfPageAddresses lists the host's own listeners so a plugin cannot register
// a "page" that is really the admin panel.
func selfPageAddresses(cfg config.Config, listenAddr string) []string {
	addresses := []string{listenAddr}
	if !cfg.UsesAutoListen() {
		addresses = append(addresses, cfg.ListenAddr)
	}
	if cfg.PublicBaseURL != "" {
		addresses = append(addresses, cfg.PublicBaseURL)
	}
	return addresses
}

// extensionEventSink forwards validated extension events into the engine. The
// HTTP request context ends when the batch is acknowledged, so the engine
// dispatches on its own lifetime rather than the caller's.
type extensionEventSink struct {
	engine *engine.Engine
}

func (s extensionEventSink) Submit(_ context.Context, event channel.Event) error {
	return s.engine.SubmitEvent(event)
}

func cleanupSessions(ctx context.Context, st *store.Store, logger *slog.Logger) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := st.CleanupAdminSessions(ctx); err != nil {
				logger.Debug("cleanup admin sessions", "error", err)
			}
		}
	}
}
