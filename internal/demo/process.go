// Package demo contains the demo-only process modes and the seed used by the
// isolated preview instance. Nothing here runs unless the executable is started
// with --mode=demo-process or the demo-seed subcommand; the normal host never
// imports these paths at runtime.
package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/extension"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// ProcessOptions carries the only switches a seeded package sets on its copied
// executable. Behavior "sleep" keeps the process alive without registering, so
// the panel shows it as starting; the default registers like a real extension.
type ProcessOptions struct {
	Behavior        string
	ManifestVersion string
}

// RunProcess is the body of --mode=demo-process. The package's own manifest is
// read from its working directory, so the seeded adapter.json/plugin.json is
// the single source of truth.
func RunProcess(ctx context.Context, opts ProcessOptions) error {
	logger := log.New(os.Stdout, "", log.LstdFlags)
	adapterID := strings.TrimSpace(os.Getenv("RELAYBOT_ADAPTER_ID"))
	pluginID := strings.TrimSpace(os.Getenv("RELAYBOT_PLUGIN_ID"))

	if strings.EqualFold(opts.Behavior, "sleep") {
		label := firstNonEmpty(adapterID, pluginID, "demo")
		logger.Printf("demo process %s running without registering (starting state)", label)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				logger.Printf("demo process %s exiting", label)
				return nil
			case <-ticker.C:
				logger.Printf("demo process %s alive, not registered", label)
			}
		}
	}

	var manifest protocol.Manifest
	var baseURL, token string
	if adapterID != "" {
		raw, err := readManifest(filepath.Join(packageDir("RELAYBOT_ADAPTER_PACKAGE_DIR"), "adapter.json"))
		if err != nil {
			return err
		}
		manifest = raw
		baseURL = os.Getenv("RELAYBOT_EXT_URL")
		tokenBytes, err := os.ReadFile(strings.TrimSpace(os.Getenv("RELAYBOT_EXT_TOKEN_FILE")))
		if err != nil {
			return fmt.Errorf("demo adapter: read bootstrap token: %w", err)
		}
		token = strings.TrimSpace(string(tokenBytes))
	} else if pluginID != "" {
		raw, err := readManifest(filepath.Join(packageDir(""), "plugin.json"))
		if err != nil {
			return err
		}
		manifest = raw
		baseURL = os.Getenv("RELAYBOT_HOST_URL")
		token = strings.TrimSpace(os.Getenv("RELAYBOT_BOOTSTRAP_TOKEN"))
	} else {
		return errors.New("demo process: RELAYBOT_ADAPTER_ID or RELAYBOT_PLUGIN_ID is required")
	}

	if override := strings.TrimSpace(opts.ManifestVersion); override != "" {
		manifest.Version = override
	}
	if err := manifest.Validate(); err != nil {
		return fmt.Errorf("demo process: manifest: %w", err)
	}

	client, err := extension.New(extension.Config{BaseURL: baseURL, BootstrapToken: token})
	if err != nil {
		return err
	}

	// Registration may race the host's own start-up. Keep retrying with the
	// same credentials until the host answers; a seeded adapter is started by
	// the runner right after the panel host binds its listener.
	for {
		if ctx.Err() != nil {
			return nil
		}
		session, err := client.Register(ctx, manifest)
		if err == nil {
			logger.Printf("demo %s %s registered session=%s", manifest.Kind, manifest.ID, session.ID)
			if manifest.Kind == protocol.KindAdapter {
				reportChannels(ctx, logger, session, manifest)
			}
			stopLogging := make(chan struct{})
			defer close(stopLogging)
			go logHeartbeat(logger, manifest, stopLogging)
			err = session.Run(ctx, nil)
			logger.Printf("demo %s %s session ended: %v", manifest.Kind, manifest.ID, err)
			return nil
		}
		logger.Printf("demo %s %s register failed: %v (retrying in 3s)", manifest.Kind, manifest.ID, err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func packageDir(envName string) string {
	if envName != "" {
		if value := strings.TrimSpace(os.Getenv(envName)); value != "" {
			return value
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return dir
}

// readManifest accepts both package documents: adapter.json and plugin.json
// carry the extension manifest under "manifest".
func readManifest(path string) (protocol.Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return protocol.Manifest{}, fmt.Errorf("demo process: read %s: %w", filepath.Base(path), err)
	}
	var document struct {
		Manifest json.RawMessage `json:"manifest"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return protocol.Manifest{}, fmt.Errorf("demo process: decode %s: %w", filepath.Base(path), err)
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(document.Manifest, &manifest); err != nil {
		return protocol.Manifest{}, fmt.Errorf("demo process: decode manifest: %w", err)
	}
	return manifest, nil
}

// reportChannels marks every declared channel online so the panel shows account
// names instead of "unknown" on the demo adapters.
func reportChannels(ctx context.Context, logger *log.Logger, session *extension.Session, manifest protocol.Manifest) {
	now := time.Now()
	events := make([]channel.Event, 0, len(manifest.Channels))
	for index, descriptor := range manifest.Channels {
		account := descriptor.Account
		if account.ID == "" {
			account.ID = "demo-" + descriptor.ID
		}
		account.Online = true
		events = append(events, channel.Event{
			ID:         fmt.Sprintf("demo-status-%s-%d-%d", descriptor.ID, now.UnixNano(), index),
			ChannelID:  channel.ChannelID(descriptor.ID),
			Type:       channel.EventAccountStatus,
			OccurredAt: now,
			Account: &channel.AccountStatus{
				Account: channel.Account{ID: account.ID, Name: account.Name, Online: true},
				State:   channel.AccountOnline,
				Since:   now,
			},
		})
	}
	if len(events) == 0 {
		return
	}
	if err := session.SubmitEvents(ctx, events); err != nil {
		logger.Printf("demo %s report channel status failed: %v", manifest.ID, err)
		return
	}
	logger.Printf("demo %s reported %d channel(s) online", manifest.ID, len(events))
}

func logHeartbeat(logger *log.Logger, manifest protocol.Manifest, stop <-chan struct{}) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			logger.Printf("demo %s %s heartbeat", manifest.Kind, manifest.ID)
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
