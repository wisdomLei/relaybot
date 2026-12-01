package devhost

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/contact"
	"github.com/golemwx/sdk/event"
	"github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/session"

	"relaybot/adapters/golemplugin/devbridge/protocol"
)

// maxDevImageBytes mirrors the production host's image limit.
const maxDevImageBytes = 20 << 20

// InvokeFunc forwards one host capability call to the bridge server. The
// method name and JSON params are passed through unchanged, so this host stays
// a thin proxy over the server's hostcap surface.
type InvokeFunc func(ctx context.Context, method string, params, result any) error

// NewHost creates the host surface available to a development plugin.
func NewHost(invoke InvokeFunc) *plugin.Host {
	return plugin.NewHost(
		&stubAccount{},
		&messageClient{invoke: invoke},
		&stubContacts{},
		&stubRooms{},
		&stubSessions{},
		&callerClient{invoke: invoke},
		nil,
	)
}

type sessionIDKey struct{}

func withSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionIDKey{}, strings.TrimSpace(id))
}

func sessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(sessionIDKey{}).(string)
	return value
}

type messageClient struct {
	invoke InvokeFunc
}

func (c *messageClient) SendText(ctx context.Context, target, text string, mentions []string) (*message.SendResult, error) {
	if strings.TrimSpace(target) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_text", "target is empty")
	}
	if strings.TrimSpace(text) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_text", "text is empty")
	}
	if c.invoke == nil {
		return nil, unimplemented("messages.send_text")
	}
	var result protocol.SendResultDTO
	err := c.invoke(ctx, protocol.MethodSendText, protocol.SendTextParams{
		Target: target, Text: text, Mentions: mentions,
	}, &result)
	if err != nil {
		return nil, err
	}
	return protocol.SendResultFromDTO(&result), nil
}

func (c *messageClient) SendApp(context.Context, string, message.App) (*message.SendResult, error) {
	return nil, unimplemented("messages.send_app")
}

func (c *messageClient) SendMedia(ctx context.Context, target string, upload message.Upload) (*message.SendResult, error) {
	if strings.TrimSpace(target) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "target is empty")
	}
	if upload.Type != message.TypeImage {
		return nil, unimplemented("messages.send_media")
	}
	if upload.Reader == nil {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "upload reader is missing")
	}
	if c.invoke == nil {
		return nil, unimplemented("messages.send_media")
	}
	data, err := io.ReadAll(io.LimitReader(upload.Reader, maxDevImageBytes+1))
	if err != nil {
		return nil, sdk.NewError(sdk.CategoryInternal, "messages.send_media", "read image failed")
	}
	if len(data) == 0 {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "image is empty")
	}
	if len(data) > maxDevImageBytes {
		return nil, sdk.NewError(sdk.CategoryResourceExhausted, "messages.send_media", "image is too large")
	}
	if upload.Size > 0 && int64(len(data)) != upload.Size {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "image size does not match the declared size")
	}
	var result protocol.SendResultDTO
	err = c.invoke(ctx, protocol.MethodSendMedia, protocol.SendMediaParams{
		Target: target, Name: upload.Name, Type: uint8(upload.Type), Data: data,
	}, &result)
	if err != nil {
		return nil, err
	}
	return protocol.SendResultFromDTO(&result), nil
}

func (c *messageClient) Forward(context.Context, string, message.Message) (*message.SendResult, error) {
	return nil, unimplemented("messages.forward")
}

func (c *messageClient) Revoke(context.Context, message.SendResult) error {
	return unimplemented("messages.revoke")
}

func (c *messageClient) Download(ctx context.Context, source message.Message) (io.ReadCloser, error) {
	if c.invoke == nil {
		return nil, unimplemented("messages.download")
	}
	var result protocol.DownloadResult
	err := c.invoke(ctx, protocol.MethodDownload, protocol.DownloadParams{
		Message: protocol.MessageToDTO(&source),
	}, &result)
	if err != nil {
		return nil, err
	}
	if len(result.Data) == 0 {
		return nil, sdk.NewError(sdk.CategoryNotFound, "messages.download", "image is empty")
	}
	return io.NopCloser(bytes.NewReader(result.Data)), nil
}

type stubAccount struct{}

func (*stubAccount) Current(context.Context) (*sdk.Account, error) {
	return nil, unimplemented("account.current")
}

type stubContacts struct{}

func (*stubContacts) Find(context.Context, contact.Selector) (*contact.Contact, error) {
	return nil, unimplemented("contacts.find")
}

type stubRooms struct{}

func (*stubRooms) Get(context.Context, string) (*chatroom.Chatroom, error) {
	return nil, unimplemented("chatrooms.get")
}

func (*stubRooms) Members(context.Context, string) ([]chatroom.Member, error) {
	return nil, unimplemented("chatrooms.members")
}

type stubSessions struct{}

func (*stubSessions) Acquire(context.Context, string, []event.Topic) (*session.Lease, error) {
	return nil, unimplemented("sessions.acquire")
}

func (*stubSessions) Renew(context.Context, string, time.Duration) (*session.Lease, error) {
	return nil, unimplemented("sessions.renew")
}

func (*stubSessions) Release(context.Context, string) error {
	return unimplemented("sessions.release")
}

type callerClient struct {
	invoke InvokeFunc
}

// Cross-plugin calls are unavailable in the development host.
func (c *callerClient) Call(context.Context, capability.Request) (*capability.Result, error) {
	return nil, unimplemented("capability.call")
}

func unimplemented(operation string) error {
	return sdk.NewError(sdk.CategoryUnimplemented, operation, "not available in the development host")
}
