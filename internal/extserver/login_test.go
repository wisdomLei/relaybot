package extserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/extension"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func loginManifest(id string, methods ...string) protocol.Manifest {
	manifest := testManifest(id, "wechat:default")
	manifest.Channels[0].Login = &protocol.LoginDescription{Methods: methods}
	return manifest
}

// readCommands opens the adapter side of the command stream and returns the
// frames the host sends.
func readCommands(ctx context.Context, f *fixture, session *extension.Session) (<-chan protocol.Frame, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		f.http.URL+"/v1/sessions/"+session.ID+"/commands", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+session.Token)
	request.Header.Set("Accept", "text/event-stream")
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, errors.New("command stream failed")
	}
	frames := make(chan protocol.Frame, 4)
	go func() {
		defer response.Body.Close()
		defer close(frames)
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		for scanner.Scan() {
			line := strings.TrimSuffix(scanner.Text(), "\r")
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var frame protocol.Frame
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
				return
			}
			frames <- frame
		}
	}()
	return frames, nil
}

// postResult posts one result frame the way an adapter does.
func postResult(ctx context.Context, f *fixture, session *extension.Session, frame protocol.Frame) error {
	body, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		f.http.URL+"/v1/sessions/"+session.ID+"/results", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+session.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
		return errors.New("post result failed: " + string(data))
	}
	return nil
}

func TestStartLoginReturnsQR(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, loginManifest("wechat", "qr"))

	expires := time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	frames, err := readCommands(ctx, f, session)
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		select {
		case frame := <-frames:
			if frame.Type != protocol.FrameLoginStart {
				t.Errorf("frame type = %q", frame.Type)
				return
			}
			var command protocol.LoginStartCommand
			if err := frame.DecodePayload(&command); err != nil {
				t.Error(err)
				return
			}
			if command.ChannelID != "wechat:default" || command.Refresh {
				t.Errorf("login.start payload = %+v", command)
			}
			// The post uses its own context: the caller's ctx is cancelled as
			// soon as StartLogin returns, which may be before this goroutine
			// gets to post.
			postCtx, postCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer postCancel()
			result, err := protocol.NewLoginQRResultFrame(frame.ID, protocol.LoginQR{
				ChannelID: "wechat:default",
				DataURL:   "data:image/png;base64,AAAA",
				ExpiresAt: expires,
				Status:    protocol.LoginWaiting,
			})
			if err != nil {
				t.Error(err)
				return
			}
			if err := postResult(postCtx, f, session, result); err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("no login.start command arrived")
		}
	}()

	result, err := f.server.StartLogin(ctx, "wechat:default", false)
	if err != nil {
		t.Fatalf("start login: %v", err)
	}
	if result.ChannelID != "wechat:default" || result.Status != protocol.LoginWaiting {
		t.Fatalf("result = %+v", result)
	}
	if result.QRDataURL != "data:image/png;base64,AAAA" || !result.ExpiresAt.Equal(expires) {
		t.Fatalf("qr lost: %+v", result)
	}
}

func TestSubmitLoginRejectsUndeclaredMethodAndUnknownChannel(t *testing.T) {
	f := newFixture(t, time.Second)
	f.register(t, loginManifest("wechat", "qr"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := f.server.SubmitLogin(ctx, "wechat:default", "wxid_a", "secret"); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("password login on a qr-only channel: %v", err)
	}
	if _, err := f.server.StartLogin(ctx, "missing:channel", false); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("unknown channel: %v", err)
	}
	if _, err := f.server.CancelLogin(ctx, "missing:channel"); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("unknown channel cancel: %v", err)
	}
}

// TestSubmitLoginDoesNotLogPassword drives a full login.submit round trip with a
// recording logger and asserts the password never reaches it.
func TestSubmitLoginDoesNotLogPassword(t *testing.T) {
	buffer := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := newFixtureWith(t, time.Second, func(cfg *Config) { cfg.Logger = logger })
	session := f.register(t, loginManifest("wechat", "password"))

	const password = "{{PASSWORD_meg59nhq}}"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	frames, err := readCommands(ctx, f, session)
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		select {
		case frame := <-frames:
			if frame.Type != protocol.FrameLoginSubmit {
				t.Errorf("frame type = %q", frame.Type)
				return
			}
			var command protocol.LoginSubmitCommand
			if err := frame.DecodePayload(&command); err != nil {
				t.Error(err)
				return
			}
			if command.Password != password || command.Username != "wxid_a" {
				t.Errorf("credentials lost: %+v", command)
			}
			postCtx, postCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer postCancel()
			result, err := protocol.NewLoginStatusResultFrame(frame.ID, protocol.LoginStatus{
				ChannelID: command.ChannelID, Status: protocol.LoginSuccess,
			})
			if err != nil {
				t.Error(err)
				return
			}
			if err := postResult(postCtx, f, session, result); err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("no login.submit command arrived")
		}
	}()

	result, err := f.server.SubmitLogin(ctx, "wechat:default", "wxid_a", password)
	if err != nil {
		t.Fatalf("submit login: %v", err)
	}
	if result.Status != protocol.LoginSuccess {
		t.Fatalf("result = %+v", result)
	}
	logs := buffer.String()
	if strings.Contains(logs, password) {
		t.Fatalf("password reached the log: %s", logs)
	}
	if !strings.Contains(logs, "login submit") || !strings.Contains(logs, "wechat:default") {
		t.Fatalf("login submit was not logged at all: %s", logs)
	}
	if !strings.Contains(logs, "wxid_a") {
		t.Fatalf("username missing from the log: %s", logs)
	}
}

func TestLoginAnswerForAnotherChannelIsRejected(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, loginManifest("wechat", "qr"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	frames, err := readCommands(ctx, f, session)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		select {
		case frame := <-frames:
			postCtx, postCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer postCancel()
			result, err := protocol.NewLoginQRResultFrame(frame.ID, protocol.LoginQR{
				ChannelID: "other:channel", DataURL: "data:image/png;base64,AAAA",
			})
			if err != nil {
				t.Error(err)
				return
			}
			if err := postResult(postCtx, f, session, result); err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("no login.start command arrived")
		}
	}()
	if _, err := f.server.StartLogin(ctx, "wechat:default", false); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("cross-channel answer accepted: %v", err)
	}
}
