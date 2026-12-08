package extserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func registerWithToken(t *testing.T, f *fixture, token string, manifest protocol.Manifest) int {
	t.Helper()
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, f.http.URL+"/v1/register", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	return response.StatusCode
}

func TestStartTokenRegistersOnceForBoundPlugin(t *testing.T) {
	f := newFixture(t, time.Second)
	token, err := f.server.IssueStartToken("reader", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := registerWithToken(t, f, token, pluginManifest("reader", "")); code != http.StatusOK {
		t.Fatalf("first register status = %d", code)
	}
	if code := registerWithToken(t, f, token, pluginManifest("reader", "")); code != http.StatusUnauthorized {
		t.Fatalf("reused start token status = %d, want 401", code)
	}
}

func TestStartTokenIsBoundToPluginID(t *testing.T) {
	f := newFixture(t, time.Second)
	token, err := f.server.IssueStartToken("reader", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := registerWithToken(t, f, token, pluginManifest("other", "")); code != http.StatusUnauthorized {
		t.Fatalf("token for another plugin status = %d, want 401", code)
	}
	if code := registerWithToken(t, f, "not-a-token", pluginManifest("reader", "")); code != http.StatusUnauthorized {
		t.Fatalf("unknown token status = %d, want 401", code)
	}
}

func TestStartTokenExpires(t *testing.T) {
	f := newFixture(t, time.Second)
	token, err := f.server.IssueStartToken("reader", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if code := registerWithToken(t, f, token, pluginManifest("reader", "")); code != http.StatusUnauthorized {
		t.Fatalf("expired token status = %d, want 401", code)
	}
}

func TestStartTokenReconcilesInstalledManifest(t *testing.T) {
	rejected := errors.New("manifest changed")
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.AcceptPluginStart = func(manifest protocol.Manifest) error {
			if manifest.Version != "1.0.0" {
				return rejected
			}
			return nil
		}
	})
	token, err := f.server.IssueStartToken("reader", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if code := registerWithToken(t, f, token, pluginManifest("reader", "")); code != http.StatusOK {
		t.Fatalf("matching manifest status = %d, want 200", code)
	}

	// A start token bound to the same id but a different manifest is refused.
	token, err = f.server.IssueStartToken("reader", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	changed := pluginManifest("reader", "")
	changed.Version = "2.0.0"
	if code := registerWithToken(t, f, token, changed); code != http.StatusConflict {
		t.Fatalf("changed manifest status = %d, want 409", code)
	}
}

func TestBootstrapTokenSkipsManifestReconciliation(t *testing.T) {
	calls := 0
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.AcceptPluginStart = func(protocol.Manifest) error {
			calls++
			return errors.New("must not run for the bootstrap token")
		}
	})
	if code := registerWithToken(t, f, "bootstrap", pluginManifest("reader", "")); code != http.StatusOK {
		t.Fatalf("bootstrap registration status = %d, want 200", code)
	}
	if calls != 0 {
		t.Fatalf("reconciliation ran %d times for a bootstrap registration", calls)
	}
}
