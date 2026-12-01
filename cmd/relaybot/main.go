// Command relaybot is the host process: it supervises Golem Core, runs the plugin
// supervisor and message engine, and serves the admin panel on loopback.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"relaybot/adapters/golemplugin"
	"relaybot/adapters/golemplugin/devbridge"
	"relaybot/adapters/wechat"
	"relaybot/adapters/wechat/coremgr"
	"relaybot/adapters/wechat/names"
	"relaybot/channel"
	"relaybot/internal/channelhub"
	"relaybot/internal/channelstatus"
	"relaybot/internal/config"
	"relaybot/internal/directory"
	"relaybot/internal/engine"
	"relaybot/internal/extserver"
	"relaybot/internal/logging"
	"relaybot/internal/pluginhost"
	"relaybot/internal/store"
	"relaybot/internal/toolregistry"
	"relaybot/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("relaybot exited", "error", err)
		os.Exit(1)
	}
}

// run 是“组装根”（composition root）：所有具体实现只在这里 new 出来，
// 再以接口形式注入 engine、web、supervisor。main 本身只处理退出码。
//
// Go: 长函数在这里是刻意的——它展示整个进程的启动顺序和依赖关系；
// 具体逻辑都在各自包里，不是把业务塞进 main。
func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	coreCfg, err := wechat.LoadCoreConfig(cfg.Root, cfg.DataDir)
	if err != nil {
		return err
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

	// Go: signal.NotifyContext 把“收到 Ctrl+C / SIGTERM”变成一个普通的
	// context 取消事件。后面的 goroutine 只需要监听 ctx.Done()，不必各自
	// 注册信号处理器；defer cancel() 是为了释放信号监听的内部资源。
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Golem Core is a WeChat-side dependency, not a host requirement. On a
	// machine without the Core executable (for example macOS or Linux while
	// only the WeChat adapter needs it) the host still starts: the panel, the
	// plugin supervisor and the database work, and the WeChat channel simply
	// reports itself as unavailable.
	coreReady := coreCfg.Available()
	var coreManager *coremgr.Manager
	if coreReady {
		coreManager, err = coremgr.New(coremgr.Options{
			Executable: coreCfg.Executable,
			WorkDir:    coreCfg.WorkDir,
			Addr:       coreCfg.Addr,
			DataDir:    cfg.DataDir,
			Logger:     logger,
		})
		if err != nil {
			return err
		}
	} else {
		coreManager = coremgr.NewDisabled(coremgr.Options{Addr: coreCfg.Addr, Logger: logger})
		logger.Warn("Golem Core not found; starting without the WeChat channel",
			"core_executable", coreCfg.Executable)
	}

	// Group-name resolution is channel-neutral; the adapter supplies only the
	// ID syntax policy. The engine and panel both use this resolver.
	groupDirectory := directory.New(st, wechat.GroupIDs{})

	pluginBackend := wechat.NewPluginBackend(coreManager)
	supervisor := pluginhost.New(cfg, st, pluginBackend, golemplugin.NewRuntime(), logger)
	if err := supervisor.InstallBuiltins(ctx); err != nil {
		logger.Warn("install builtin plugins", "error", err)
	}
	messageEngine := engine.New(cfg, st, supervisor, logger)
	messageEngine.SetDirectory(groupDirectory)
	// The hub starts empty and accepts adapters at runtime. The in-process
	// WeChat adapter registers below; extension adapters register over the
	// extension protocol after the host starts listening.
	hub, hubErr := channelhub.New()
	if hubErr != nil {
		return hubErr
	}
	messageEngine.SetChannelHub(hub)
	channelStatus := channelstatus.New()
	messageEngine.SetChannelStatus(channelStatus)

	// Tool plugins are optional MCP servers. A broken configuration record or
	// an unstartable server is reported per plugin and never prevents the IM
	// host from starting.
	toolOptions := toolregistry.Options{
		Logger:      logger,
		Version:     "dev",
		MemoryLimit: cfg.PluginMemoryLimit,
		Audit: func(ctx context.Context, actor, action, subject, detail string) {
			_ = st.AddAudit(ctx, actor, action, subject, detail)
		},
	}
	toolRegistry := toolregistry.New(toolOptions)
	if _, statErr := os.Stat(cfg.ToolsFile); statErr == nil {
		loaded, loadErr := toolregistry.Open(ctx, cfg.ToolsFile, toolOptions)
		if loadErr != nil {
			logger.Warn("load tool plugins", "file", cfg.ToolsFile, "error", loadErr)
		} else {
			toolRegistry = loaded
			logger.Info("tool registry enabled",
				"file", cfg.ToolsFile, "servers", len(loaded.Snapshot()))
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		logger.Warn("inspect tool plugin config", "file", cfg.ToolsFile, "error", statErr)
	}

	var wechatChannelID channel.ChannelID
	if coreReady {
		wechatAdapter := wechat.New(coreManager.Client(), coreManager)
		if err := hub.Register(wechatAdapter); err != nil {
			return err
		}
		wechatChannelID = wechatAdapter.ID()
		messageEngine.SetQuoteReference(wechatChannelID, wechatAdapter)
		messageEngine.SetChannelAccount(wechatChannelID, wechatAdapter)
		messageEngine.SetLegacyConversationIDs(wechatChannelID)
		messageEngine.SetEventSource(wechatAdapter)
	}

	// Go: 后台任务的常见收尾模式——goroutine 结束时 close(done)，
	// 主流程在最后用 select { case <-done: case <-shutdownCtx.Done(): }
	// 等待它，超时也不会卡死整个进程。coreDone 是无缓冲 channel，只用于
	// 广播“已退出”这个信号。
	coreDone := make(chan struct{})
	go func() {
		defer close(coreDone)
		coreManager.Run(ctx)
	}()

	supervisor.StartAll(ctx)

	var extServer *extserver.Server
	var extHTTP *http.Server
	var extDone chan error
	if cfg.ExtListenAddr != "" {
		token := strings.TrimSpace(os.Getenv("RELAYBOT_EXT_TOKEN"))
		if token == "" {
			token, err = extserver.EnsureBootstrapToken(cfg.ExtTokenPath)
			if err != nil {
				return err
			}
		}
		extServer, err = extserver.New(extserver.Config{
			BootstrapToken:  token,
			Logger:          logger,
			RemoteAllowlist: cfg.ExtRemoteAllowlist,
			Events:          extensionEventSink{engine: messageEngine},
			OnChannel: func(sender channelhub.Sender) {
				if err := hub.Register(sender); err != nil {
					logger.Warn("register extension channel", "error", err, "channel", sender.ID())
					return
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
		})
		if err != nil {
			return err
		}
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
		logger.Info("extension protocol enabled",
			"addr", listener.Addr().String(), "token_file", cfg.ExtTokenPath)
	}

	var devRegistry *devbridge.Registry
	var devServer *devbridge.Server
	var devToken string
	var devDone chan error
	var devHostCalls *devbridge.HostCallsAdapter
	if cfg.DevBridgeAddr != "" {
		token, tokenErr := devbridge.EnsureToken(cfg.DevTokenPath)
		if tokenErr != nil {
			return tokenErr
		}
		devToken = token
		devHostCalls = devbridge.NewHostCalls(st, pluginBackend, supervisor, supervisor.Quotes(), logger)
		devRegistry = devbridge.NewRegistry(devbridge.Options{
			Allowlist: cfg.DevPluginsAllowlist,
			Conflict:  supervisor.LocalConflict,
			OnReserve: func(info devbridge.SessionInfo) error {
				return supervisor.ReserveRemoteCapabilities(info.PluginID, info.Capabilities)
			},
			OnRelease: func(info devbridge.SessionInfo) {
				supervisor.ReleaseRemoteCapabilities(info.PluginID)
			},
			HostCalls: devHostCalls,
			Audit: func(action, subject, detail string) {
				_ = st.AddAudit(context.Background(), "devhost", action, subject, detail)
			},
			Logger: logger,
		})
		server, serverErr := devbridge.NewServer(cfg.DevBridgeAddr, token, devRegistry, logger)
		if serverErr != nil {
			return serverErr
		}
		devServer = server
		supervisor.AttachRemote(devRegistry)
		devDone = make(chan error, 1)
		go func() { devDone <- devServer.Run(ctx) }()
		logger.Info("development bridge enabled", "addr", devServer.Addr())
	}

	var nameResolver *names.Resolver
	if coreReady {
		nameResolver = names.New(st, coreManager.Client(), logger)
		messageEngine.SetChannelNameResolver(wechatChannelID, nameResolver)
		go nameResolver.Run(ctx)
	}
	engineDone := make(chan struct{})
	if coreReady {
		go func() {
			defer close(engineDone)
			messageEngine.Run(ctx)
		}()
	} else {
		close(engineDone)
	}

	panel, err := web.New(cfg, st, supervisor, logger)
	if err != nil {
		return err
	}
	panel.MountAdapterPage("/adapters/wechat", "微信", wechat.NewConsole(coreManager))
	panel.SetDevBridge(devRegistry, devToken, cfg.DevBridgeAddr, cfg.DevPluginsAllowlist)
	panel.SetDirectory(groupDirectory)
	panel.SetChannelStatus(channelStatus)
	panel.SetToolRegistry(toolRegistry)
	if nameResolver != nil {
		panel.SetNameResolver(nameResolver)
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- panel.Run(ctx) }()

	go cleanupSessions(ctx, st, logger)

	logger.Info("relaybot started",
		"listen", cfg.ListenAddr,
		"core", coreCfg.Addr,
		"data_dir", cfg.DataDir,
		"plugins_dir", cfg.BuiltinPluginsDir,
	)

	// Go: select 会在多个 channel 中挑第一个就绪的。这里任何一个组件异常
	// 退出都会 cancel 整个 ctx，让其余组件一起走关停流程；<-ctx.Done()
	// 表示是用户/系统主动要求退出，不是故障。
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
	case err := <-devDone:
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.Error("development bridge stopped", "error", err)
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
	toolRegistry.Shutdown(shutdownCtx)
	if devRegistry != nil {
		devRegistry.Shutdown(shutdownCtx)
	}
	if devServer != nil {
		if err := devServer.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			logger.Warn("stop development bridge", "error", err)
		}
	}
	supervisor.Shutdown(shutdownCtx)
	if err := coreManager.Stop(shutdownCtx); err != nil {
		logger.Warn("stop core", "error", err)
	}
	select {
	case <-engineDone:
	case <-shutdownCtx.Done():
	}
	select {
	case <-coreDone:
	case <-shutdownCtx.Done():
	}
	logger.Info("relaybot stopped")
	return nil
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
