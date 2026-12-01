package devhost

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golemwx/sdk/message"

	"relaybot/adapters/golemplugin/devbridge/protocol"
)

func TestBridgeHostInvokeForwardsQuotedDownload(t *testing.T) {
	const token = "download-test-token"
	raw := []byte(`<msg><appmsg><refermsg><type>3</type></refermsg></appmsg></msg>`)
	var received protocol.HostInvokeRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/sessions/session-1/host/invoke" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		result, err := json.Marshal(protocol.DownloadResult{Data: []byte("image-bytes"), ContentType: "image/png"})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.HostInvokeResponse{OK: true, Result: result})
	}))
	t.Cleanup(server.Close)

	bridge, err := NewBridge(server.URL, token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewBridge() error = %v", err)
	}
	var downloaded protocol.DownloadResult
	err = bridge.HostInvoke(context.Background(), "session-1", protocol.MethodDownload, protocol.DownloadParams{
		Message: protocol.MessageToDTO(&message.Message{Type: message.TypeText, Raw: raw}),
	}, &downloaded)
	if err != nil {
		t.Fatalf("HostInvoke() error = %v", err)
	}
	if string(downloaded.Data) != "image-bytes" || downloaded.ContentType != "image/png" {
		t.Fatalf("data = %q, contentType = %q", downloaded.Data, downloaded.ContentType)
	}
	if received.V != protocol.Version || received.Method != protocol.MethodDownload {
		t.Fatalf("forwarded request = %+v", received)
	}
	var params protocol.DownloadParams
	if err := json.Unmarshal(received.Params, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if params.Message == nil || string(params.Message.Raw) != string(raw) {
		t.Fatalf("forwarded message = %+v", params.Message)
	}
}
