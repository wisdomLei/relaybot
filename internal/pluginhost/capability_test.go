package pluginhost

import (
	"context"
	"strings"
	"testing"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

func TestSharedKeywordCapabilityDoesNotConflict(t *testing.T) {
	supervisor := New(config.Config{}, nil, nil, nil, nil)
	specs := []pluginabi.CapabilitySpec{{Name: domain.CapabilityKeyword}}
	if err := supervisor.registerCapabilities("echo", specs); err != nil {
		t.Fatalf("register echo: %v", err)
	}
	if err := supervisor.registerCapabilities("archive", specs); err != nil {
		t.Fatalf("register archive: %v", err)
	}
	// Registering the same plugin twice must not duplicate the owner entry.
	if err := supervisor.registerCapabilities("archive", specs); err != nil {
		t.Fatalf("re-register archive: %v", err)
	}
	supervisor.mu.Lock()
	owners := append([]string(nil), supervisor.capOwners[strings.ToLower(domain.CapabilityKeyword)]...)
	supervisor.mu.Unlock()
	if len(owners) != 2 || owners[0] != "echo" || owners[1] != "archive" {
		t.Fatalf("owners = %#v", owners)
	}

	// Cross-plugin calls cannot pick between two keyword providers.
	if _, err := supervisor.CallFrom(context.Background(), "other", pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword}); err == nil {
		t.Fatal("ambiguous capability call should fail")
	}

	supervisor.unregisterCapabilities("archive")
	supervisor.mu.Lock()
	owners = append([]string(nil), supervisor.capOwners[strings.ToLower(domain.CapabilityKeyword)]...)
	supervisor.mu.Unlock()
	if len(owners) != 1 || owners[0] != "echo" {
		t.Fatalf("owners after unregister = %#v", owners)
	}
	supervisor.unregisterCapabilities("echo")
	supervisor.mu.Lock()
	_, exists := supervisor.capOwners[strings.ToLower(domain.CapabilityKeyword)]
	supervisor.mu.Unlock()
	if exists {
		t.Fatal("empty capability entry should be removed")
	}
}
