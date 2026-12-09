package app

import (
	"context"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/pluginruntime"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/internal/web"
)

// pluginControl adapts the plugin runtime to the panel's lifecycle interface.
// The web layer never imports the process supervisor or the runtime directly.
type pluginControl struct {
	runtime *pluginruntime.Runtime
}

func (p pluginControl) InstallPackage(ctx context.Context, zipPath string) (web.PluginInstallView, error) {
	item, err := p.runtime.InstallPackage(ctx, zipPath)
	if err != nil {
		return web.PluginInstallView{}, err
	}
	return installView(item), nil
}

// PreviewPackage reads the uploaded zip without extracting or executing it.
// The upload token and expiry are added by the web handler that owns the temp
// file cache.
func (p pluginControl) PreviewPackage(zipPath string) (web.PluginPackagePreview, error) {
	preview, err := p.runtime.PreviewPackage(zipPath)
	if err != nil {
		return web.PluginPackagePreview{}, err
	}
	tools := make([]web.PluginToolPreview, 0, len(preview.Tools))
	for _, tool := range preview.Tools {
		tools = append(tools, web.PluginToolPreview{Name: tool.Name, Description: tool.Description})
	}
	view := web.PluginPackagePreview{
		ID: preview.ID, Version: preview.Version, DisplayName: preview.DisplayName,
		Entry: preview.Entry, Permissions: preview.Permissions, Events: preview.Events,
		Tools: tools, SettingsSchema: preview.SettingsSchema,
		AccessMode: preview.AccessMode, DataScope: preview.DataScope, SendScope: preview.SendScope,
		PackageSize: preview.PackageSize, PackageHash: preview.PackageHash,
	}
	if preview.Runtime == pluginpkg.RuntimeScript {
		limits := preview.Limits
		permissions := preview.RuntimePermissions
		view.Runtime = preview.Runtime
		view.Engine = preview.Engine
		view.Limits = &limits
		view.RuntimePermissions = &permissions
	}
	return view, nil
}

func (p pluginControl) Start(ctx context.Context, pluginID string) error {
	return p.runtime.StartInstalled(ctx, pluginID)
}

func (p pluginControl) Stop(ctx context.Context, pluginID string) error {
	return p.runtime.StopInstalled(ctx, pluginID)
}

func (p pluginControl) Restart(ctx context.Context, pluginID string) error {
	return p.runtime.RestartInstalled(ctx, pluginID)
}

func (p pluginControl) Logs(ctx context.Context, pluginID string, tail int) (string, error) {
	return p.runtime.InstalledLogs(ctx, pluginID, tail)
}

func (p pluginControl) Status(ctx context.Context, pluginID string) (web.PluginProcessView, error) {
	status, err := p.runtime.InstalledStatus(ctx, pluginID)
	if err != nil {
		return web.PluginProcessView{}, err
	}
	return web.PluginProcessView{
		Running: status.Running, PID: status.PID,
		StartedAt: status.StartedAt, ExitCode: status.ExitCode,
		ExitedAt: status.ExitedAt,
	}, nil
}

func (p pluginControl) SetAutostart(ctx context.Context, pluginID string, autostart bool) error {
	return p.runtime.SetAutostart(ctx, pluginID, autostart)
}

func (p pluginControl) ListInstalled(ctx context.Context) ([]web.PluginInstallView, error) {
	items, err := p.runtime.ListInstalled(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]web.PluginInstallView, 0, len(items))
	for _, item := range items {
		views = append(views, installView(item))
	}
	return views, nil
}

func (p pluginControl) RunnerConfigured() bool {
	return p.runtime.RunnerConfigured()
}

func installView(item store.PluginInstallation) web.PluginInstallView {
	installedAt, _ := time.Parse(time.RFC3339Nano, item.InstalledAt)
	view := web.PluginInstallView{
		ID: item.PluginID, DisplayName: item.DisplayName, Version: item.Version,
		Autostart: item.Autostart, InstalledAt: installedAt,
		Entry: item.Entry, ExecutableHash: item.ExecutableHash, PackageHash: item.PackageHash,
	}
	if item.Runtime == pluginpkg.RuntimeScript {
		view.Runtime = item.Runtime
		view.Engine = item.Engine
	}
	return view
}
