package pluginhost

import (
	"context"
	"os"
	"os/exec"

	"github.com/golemwx/sdk/capability"
	sdkplugin "github.com/golemwx/sdk/plugin"
	hclog "github.com/hashicorp/go-hclog"
	hpluginrunner "github.com/hashicorp/go-plugin/runner"

	"relaybot/adapters/golemplugin/abi"
	"relaybot/adapters/golemplugin/hostcap"
	"relaybot/internal/pluginabi"
	"relaybot/internal/pluginproc"
	"relaybot/internal/process"
)

// sdkRuntime lets the supervisor's Windows integration tests launch real
// fixture plugins. Production wiring injects adapters/golemplugin instead.
type sdkRuntime struct{}

func (sdkRuntime) Start(ctx context.Context, options StartOptions) (Client, error) {
	job, err := process.NewJob(options.MemoryLimit)
	if err != nil {
		return nil, err
	}
	host := hostcap.New(hostcap.Options{
		PluginID: options.PluginID, Store: options.Store, Backend: options.Backend,
		Router: options.Router, Logger: options.Logger, Quotes: options.Quotes,
	})
	environment := append(os.Environ(), options.Env...)
	executable := options.Executable
	client, err := sdkplugin.Start(ctx, sdkplugin.ClientOptions{
		Command:  exec.Command(executable),
		PluginID: options.PluginID,
		Host:     host,
		RunnerFunc: func(logger hclog.Logger, spec *exec.Cmd, _ string) (hpluginrunner.Runner, error) {
			return pluginproc.New(logger, pluginproc.Options{
				Executable: executable, Dir: options.InstallDir, Environment: environment,
				Spec: spec, ExpectedPath: executable, Job: job,
			})
		},
		ConfigClient: &hostcap.ConfigClient{Store: options.Store, PluginID: options.PluginID},
		Config:       options.Config,
		DataRoot:     options.DataRoot,
		StartTimeout: options.StartTimeout,
		Logger:       options.Logger,
	})
	if err != nil {
		_ = job.Close()
		return nil, err
	}
	return &sdkTestClient{client: client, job: job}, nil
}

type sdkTestClient struct {
	client *sdkplugin.Client
	job    *process.Job
}

func (c *sdkTestClient) Descriptor() pluginabi.Descriptor {
	return abi.DescriptorFromSDK(c.client.Descriptor())
}

func (c *sdkTestClient) Load(ctx context.Context) error  { return c.client.Load(ctx) }
func (c *sdkTestClient) Start(ctx context.Context) error { return c.client.Start(ctx) }
func (c *sdkTestClient) Stop(ctx context.Context) error  { return c.client.Stop(ctx) }
func (c *sdkTestClient) Unload(ctx context.Context) error {
	return c.client.Unload(ctx)
}

func (c *sdkTestClient) Close() error {
	err := c.client.Close()
	_ = c.job.Close()
	return err
}

func (c *sdkTestClient) Exited() bool { return c.client.Exited() }
func (c *sdkTestClient) PID() string  { return c.client.PID() }

func (c *sdkTestClient) HandleCapability(ctx context.Context, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	result, err := c.client.HandleCapability(ctx, capability.Request{
		Name: request.Name, ContentType: request.ContentType, Payload: request.Payload,
	})
	if err != nil {
		return pluginabi.CapabilityResult{}, err
	}
	return pluginabi.CapabilityResult{ContentType: result.ContentType, Payload: result.Payload}, nil
}

func (c *sdkTestClient) HandleCommand(ctx context.Context, invocation pluginabi.Invocation) error {
	return c.client.HandleCommand(ctx, abi.InvocationToSDK(invocation))
}
