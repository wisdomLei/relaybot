package extension

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

type loginAdapter struct {
	qr           protocol.LoginQR
	qrErr        error
	submitStatus protocol.LoginStatus
	submitErr    error
	cancelStatus protocol.LoginStatus
	cancelErr    error

	startChannel   string
	startRefresh   bool
	submitChannel  string
	submitUsername string
	submitPassword string
	cancelChannel  string
}

func (a *loginAdapter) StartLogin(_ context.Context, channelID string, refresh bool) (protocol.LoginQR, error) {
	a.startChannel, a.startRefresh = channelID, refresh
	return a.qr, a.qrErr
}

func (a *loginAdapter) SubmitLogin(_ context.Context, channelID, username, password string) (protocol.LoginStatus, error) {
	a.submitChannel, a.submitUsername, a.submitPassword = channelID, username, password
	return a.submitStatus, a.submitErr
}

func (a *loginAdapter) CancelLogin(_ context.Context, channelID string) (protocol.LoginStatus, error) {
	a.cancelChannel = channelID
	return a.cancelStatus, a.cancelErr
}

func TestIsLoginFrame(t *testing.T) {
	for _, frameType := range []protocol.FrameType{
		protocol.FrameLoginStart, protocol.FrameLoginSubmit, protocol.FrameLoginCancel,
	} {
		if !isLoginFrame(frameType) {
			t.Errorf("isLoginFrame(%q) = false, want true", frameType)
		}
	}
	for _, frameType := range []protocol.FrameType{
		protocol.FrameSend, protocol.FrameRecall, protocol.FrameConfig, protocol.FrameShutdown,
	} {
		if isLoginFrame(frameType) {
			t.Errorf("isLoginFrame(%q) = true, want false", frameType)
		}
	}
}

func TestHandleLoginStartReturnsQRFrame(t *testing.T) {
	expires := time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second)
	adapter := &loginAdapter{qr: protocol.LoginQR{
		DataURL:   "data:image/png;base64,AAAA",
		ExpiresAt: expires,
	}}
	frame := mustLoginFrame(t, protocol.FrameLoginStart, "call-1", protocol.LoginStartCommand{
		ChannelID: "wechat/main", Refresh: true,
	})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if result.ID != "call-1" {
		t.Fatalf("result id = %q, want call-1", result.ID)
	}
	if !result.Succeeded() {
		t.Fatalf("result failed: %v", result.ResultError())
	}
	answer, err := result.DecodeLoginAnswer()
	if err != nil {
		t.Fatalf("DecodeLoginAnswer: %v", err)
	}
	if answer.QR == nil {
		t.Fatal("answer is not a QR answer")
	}
	if answer.QR.ChannelID != "wechat/main" {
		t.Errorf("qr channel = %q, want wechat/main", answer.QR.ChannelID)
	}
	if answer.QR.DataURL != adapter.qr.DataURL {
		t.Errorf("qr data URL = %q, want %q", answer.QR.DataURL, adapter.qr.DataURL)
	}
	if !answer.QR.ExpiresAt.Equal(expires) {
		t.Errorf("qr expiry = %v, want %v", answer.QR.ExpiresAt, expires)
	}
	if adapter.startChannel != "wechat/main" || !adapter.startRefresh {
		t.Errorf("adapter got channel=%q refresh=%v", adapter.startChannel, adapter.startRefresh)
	}
}

func TestHandleLoginStartRejectsChannelMismatch(t *testing.T) {
	adapter := &loginAdapter{qr: protocol.LoginQR{ChannelID: "wechat/other", DataURL: "data:,"}}
	frame := mustLoginFrame(t, protocol.FrameLoginStart, "call-1", protocol.LoginStartCommand{ChannelID: "wechat/main"})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if result.Succeeded() {
		t.Fatal("mismatched channel was accepted")
	}
	if !errors.Is(result.ResultError(), channel.ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", result.ResultError())
	}
}

func TestHandleLoginSubmitForwardsCredentials(t *testing.T) {
	adapter := &loginAdapter{submitStatus: protocol.LoginStatus{Status: protocol.LoginScanned}}
	frame := mustLoginFrame(t, protocol.FrameLoginSubmit, "call-2", protocol.LoginSubmitCommand{
		ChannelID: "qq/main", Username: "alice", Password: "s3cret",
	})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if !result.Succeeded() {
		t.Fatalf("result failed: %v", result.ResultError())
	}
	answer, err := result.DecodeLoginAnswer()
	if err != nil {
		t.Fatalf("DecodeLoginAnswer: %v", err)
	}
	if answer.Status == nil || answer.Status.Status != protocol.LoginScanned {
		t.Fatalf("status answer = %+v", answer.Status)
	}
	if answer.Status.ChannelID != "qq/main" {
		t.Errorf("status channel = %q, want qq/main", answer.Status.ChannelID)
	}
	if adapter.submitChannel != "qq/main" || adapter.submitUsername != "alice" || adapter.submitPassword != "s3cret" {
		t.Errorf("adapter got channel=%q username=%q password=%q",
			adapter.submitChannel, adapter.submitUsername, adapter.submitPassword)
	}
}

func TestHandleLoginCancelReturnsStatus(t *testing.T) {
	adapter := &loginAdapter{cancelStatus: protocol.LoginStatus{Status: protocol.LoginFailed, Reason: "cancelled"}}
	frame := mustLoginFrame(t, protocol.FrameLoginCancel, "call-3", protocol.LoginCancelCommand{ChannelID: "wechat/main"})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if !result.Succeeded() {
		t.Fatalf("result failed: %v", result.ResultError())
	}
	answer, err := result.DecodeLoginAnswer()
	if err != nil {
		t.Fatalf("DecodeLoginAnswer: %v", err)
	}
	if answer.Status == nil || answer.Status.Status != protocol.LoginFailed || answer.Status.Reason != "cancelled" {
		t.Fatalf("status answer = %+v", answer.Status)
	}
	if adapter.cancelChannel != "wechat/main" {
		t.Errorf("adapter got channel=%q, want wechat/main", adapter.cancelChannel)
	}
}

func TestHandleLoginStatusWithoutStatusIsInvalid(t *testing.T) {
	adapter := &loginAdapter{}
	frame := mustLoginFrame(t, protocol.FrameLoginCancel, "call-4", protocol.LoginCancelCommand{ChannelID: "wechat/main"})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if result.Succeeded() {
		t.Fatal("empty status was accepted")
	}
	if !errors.Is(result.ResultError(), channel.ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", result.ResultError())
	}
}

func TestHandleLoginUnsupportedHandler(t *testing.T) {
	frame := mustLoginFrame(t, protocol.FrameLoginStart, "call-5", protocol.LoginStartCommand{ChannelID: "wechat/main"})

	result := (&Session{}).handleLogin(context.Background(), struct{}{}, frame)

	if result.Succeeded() {
		t.Fatal("missing handler was accepted")
	}
	if !errors.Is(result.ResultError(), channel.ErrUnsupported) {
		t.Fatalf("error = %v, want ErrUnsupported", result.ResultError())
	}
}

func TestHandleLoginAdapterErrorIsPropagated(t *testing.T) {
	adapter := &loginAdapter{qrErr: errors.New("wechat not configured")}
	frame := mustLoginFrame(t, protocol.FrameLoginStart, "call-6", protocol.LoginStartCommand{ChannelID: "wechat/main"})

	result := (&Session{}).handleLogin(context.Background(), adapter, frame)

	if result.Succeeded() {
		t.Fatal("adapter error was swallowed")
	}
	if result.Error == nil || result.Error.Code != protocol.CodeInternal {
		t.Fatalf("error = %+v, want internal", result.Error)
	}
}

func mustLoginFrame(t *testing.T, frameType protocol.FrameType, commandID string, payload any) protocol.Frame {
	t.Helper()
	raw := mustMarshal(t, payload)
	return protocol.Frame{Version: protocol.FrameVersion, Type: frameType, ID: commandID, Payload: raw}
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return raw
}
