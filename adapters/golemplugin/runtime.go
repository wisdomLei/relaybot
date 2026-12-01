// Package golemplugin adapts the legacy go-plugin ABI to the platform.
//
// The supervisor, engine and panel only see internal/pluginabi; this package
// owns the vendor SDK, the plugin child process and the reverse host service.
package golemplugin

import (
	"context"
	"os"
	"os/exec"

	sdkplugin "github.com/golemwx/sdk/plugin"
	hclog "github.com/hashicorp/go-hclog"
	hpluginrunner "github.com/hashicorp/go-plugin/runner"

	"relaybot/adapters/golemplugin/abi"
	"relaybot/adapters/golemplugin/hostcap"
	"relaybot/internal/pluginabi"
	"relaybot/internal/pluginhost"
	"relaybot/internal/pluginproc"
	"relaybot/internal/process"
)

var _ pluginhost.Runtime = (*Runtime)(nil)

// Runtime launches plugin processes with the vendor SDK.
type Runtime struct{}

func NewRuntime() *Runtime { return &Runtime{} }

func (r *Runtime) Start(ctx context.Context, options pluginhost.StartOptions) (pluginhost.Client, error) {
	job, err := process.NewJob(options.MemoryLimit)
	if err != nil {
		return nil, err
	}
	host := hostcap.New(hostcap.Options{
		PluginID: options.PluginID,
		Store:    options.Store,
		Backend:  options.Backend,
		Router:   options.Router,
		Logger:   options.Logger,
		Quotes:   options.Quotes,
	})
	configClient := &hostcap.ConfigClient{Store: options.Store, PluginID: options.PluginID}
	environment := append(os.Environ(), options.Env...)
	executable := options.Executable
	sdkClient, err := sdkplugin.Start(ctx, sdkplugin.ClientOptions{
		Command:  exec.Command(executable),
		PluginID: options.PluginID,
		Host:     host,
		RunnerFunc: func(logger hclog.Logger, spec *exec.Cmd, _ string) (hpluginrunner.Runner, error) {
			return pluginproc.New(logger, pluginproc.Options{
				Executable: executable, Dir: options.InstallDir, Environment: environment,
				Spec: spec, ExpectedPath: executable, Job: job,
			})
		},
		ConfigClient: configClient,
		Config:       options.Config,
		DataRoot:     options.DataRoot,
		StartTimeout: options.StartTimeout,
		Logger:       options.Logger,
	})
	if err != nil {
		_ = job.Close()
		return nil, abi.FromSDKError(err)
	}
	return &client{sdk: sdkClient, job: job}, nil
}

type client struct {
	sdk *sdkplugin.Client
	job *process.Job
}

func (c *client) Descriptor() pluginabi.Descriptor {
	return abi.DescriptorFromSDK(c.sdk.Descriptor())
}

func (c *client) Load(ctx context.Context) error  { return abi.FromSDKError(c.sdk.Load(ctx)) }
func (c *client) Start(ctx context.Context) error { return abi.FromSDKError(c.sdk.Start(ctx)) }
func (c *client) Stop(ctx context.Context) error  { return abi.FromSDKError(c.sdk.Stop(ctx)) }

func (c *client) Unload(ctx context.Context) error {
	return abi.FromSDKError(c.sdk.Unload(ctx))
}

func (c *client) Close() error {
	err := c.sdk.Close()
	if c.job != nil {
		_ = c.job.Close()
	}
	return abi.FromSDKError(err)
}

func (c *client) Exited() bool { return c.sdk.Exited() }
func (c *client) PID() string  { return c.sdk.PID() }

func (c *client) HandleCapability(ctx context.Context, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	result, err := c.sdk.HandleCapability(ctx, abi.CapabilityRequestToSDK(request))
	if err != nil {
		return pluginabi.CapabilityResult{}, abi.FromSDKError(err)
	}
	return abi.CapabilityResultFromSDK(result), nil
}

func (c *client) HandleCommand(ctx context.Context, invocation pluginabi.Invocation) error {
	return abi.FromSDKError(c.sdk.HandleCommand(ctx, abi.InvocationToSDK(invocation)))
}
