package app

import (
	"context"
	"time"

	"github.com/wisdomLei/relaybot/internal/adapterruntime"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/internal/web"
)

// adapterControl adapts the adapter runtime to the panel's lifecycle interface.
// The web layer never imports the process supervisor or the runtime directly.
type adapterControl struct {
	runtime *adapterruntime.Runtime
}

func (a adapterControl) InstallPackage(ctx context.Context, zipPath string) (web.AdapterInstallView, error) {
	item, err := a.runtime.InstallPackage(ctx, zipPath)
	if err != nil {
		return web.AdapterInstallView{}, err
	}
	return adapterInstallView(item), nil
}

// PreviewPackage reads the uploaded zip without extracting or executing it.
// The upload token and expiry are added by the web handler.
func (a adapterControl) PreviewPackage(zipPath string) (web.AdapterPackagePreview, error) {
	preview, err := a.runtime.PreviewPackage(zipPath)
	if err != nil {
		return web.AdapterPackagePreview{}, err
	}
	channels := make([]web.AdapterChannelPreview, 0, len(preview.Channels))
	for _, channel := range preview.Channels {
		channels = append(channels, web.AdapterChannelPreview{ID: channel.ID, Name: channel.Name})
	}
	return web.AdapterPackagePreview{
		ID: preview.ID, Version: preview.Version, DisplayName: preview.DisplayName,
		Entry: preview.Entry, Args: preview.Args, Autostart: preview.Autostart,
		Platform: web.AdapterPlatformView{OS: preview.Platform.OS, Arch: preview.Platform.Arch},
		Channels: channels, Protocol: preview.Protocol,
		ManifestProtocol: preview.ManifestProtocol,
		PackageSize:      preview.PackageSize, PackageHash: preview.PackageHash,
		PrivateDependencies: preview.PrivateDependencies,
	}, nil
}

func (a adapterControl) Start(ctx context.Context, adapterID string) error {
	return a.runtime.StartInstalled(ctx, adapterID)
}

func (a adapterControl) Stop(ctx context.Context, adapterID string) error {
	return a.runtime.StopInstalled(ctx, adapterID)
}

func (a adapterControl) Restart(ctx context.Context, adapterID string) error {
	return a.runtime.RestartInstalled(ctx, adapterID)
}

func (a adapterControl) Logs(ctx context.Context, adapterID string, tail int) (string, error) {
	return a.runtime.InstalledLogs(ctx, adapterID, tail)
}

// Status exposes the runner's process view, including a process that is up but
// has not registered through the extension protocol yet. The panel uses it to
// show a just-started adapter without waiting for registration.
func (a adapterControl) Status(ctx context.Context, adapterID string) (web.AdapterProcessStatus, error) {
	status, err := a.runtime.InstalledStatus(ctx, adapterID)
	if err != nil {
		return web.AdapterProcessStatus{}, err
	}
	return web.AdapterProcessStatus{
		Running: status.Running, PID: status.PID,
		StartedAt: status.StartedAt, ExitCode: status.ExitCode,
	}, nil
}

func (a adapterControl) SetAutostart(ctx context.Context, adapterID string, autostart bool) error {
	return a.runtime.SetAutostart(ctx, adapterID, autostart)
}

func (a adapterControl) Uninstall(ctx context.Context, adapterID, disposition string) error {
	return a.runtime.UninstallAdapter(ctx, adapterID, disposition)
}

func (a adapterControl) ListInstalled(ctx context.Context) ([]web.AdapterInstallView, error) {
	items, err := a.runtime.ListInstalled(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]web.AdapterInstallView, 0, len(items))
	for _, item := range items {
		views = append(views, adapterInstallView(item))
	}
	return views, nil
}

func (a adapterControl) RunnerConfigured() bool {
	return a.runtime.RunnerConfigured()
}

func adapterInstallView(item store.AdapterInstallation) web.AdapterInstallView {
	installedAt, _ := time.Parse(time.RFC3339Nano, item.InstalledAt)
	return web.AdapterInstallView{
		ID: item.AdapterID, DisplayName: item.DisplayName, Version: item.Version,
		Autostart: item.Autostart, InstalledAt: installedAt,
		Platform: web.AdapterPlatformView{OS: item.PlatformOS, Arch: item.PlatformArch},
	}
}
