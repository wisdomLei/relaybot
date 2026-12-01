// Package channelops defines the account operations the legacy plugin ABI
// needs: reading the signed-in account, sending text/images, and downloading
// image media. The host implements the SDK-facing side; an adapter supplies a
// Backend.
//
// This is the boundary that keeps internal/pluginhost and the legacy plugin
// runtime free of IM adapter imports. The legacy go-plugin ABI is still
// WeChat-shaped in its vocabulary; only the implementation is adapter-owned.
package channelops

import (
	"context"
	"time"
)

// Chat types used by TargetInfo.
const (
	ChatGroup   = "group"
	ChatPrivate = "private"
)

// Account is the signed-in bot account.
type Account struct {
	ID     string
	Name   string
	Online bool
}

// Receipt is the adapter's acknowledgment of a send.
type Receipt struct {
	ID         uint64
	NewID      uint64
	ClientID   string
	CreatedAt  time.Time
	ServerTime time.Time
}

// Quote identifies the inbound message a reply should quote.
type Quote struct {
	NewID   uint64
	Sender  string
	Content string
}

// Contact kinds reported to the legacy SDK. They intentionally match the SDK
// enum values so the host can convert without a translation table.
type ContactKind int

const (
	ContactUnknown ContactKind = iota
	ContactPersonal
	ContactRoom
	ContactOfficial
)

// MaxImageBytes is the largest image the legacy host will upload or download.
const MaxImageBytes = 20 << 20

// TargetInfo tells the host how to interpret an opaque target ID: whether the
// conversation is a group and which contact kind to report.
type TargetInfo struct {
	ChatType string
	Kind     ContactKind
}

// ImageRequest carries everything the host knows about a message image. The
// adapter parses the raw payload, chooses between direct URLs and an opaque
// platform download, and returns the bytes.
type ImageRequest struct {
	URL      string
	ThumbURL string
	Size     uint64
	MD5      string
	Key      string
	Raw      []byte
	Sender   string
	ID       uint64
	IsImage  bool
}

// ErrorKind classifies an adapter failure.
type ErrorKind string

const (
	Unavailable     ErrorKind = "unavailable"
	NotFound        ErrorKind = "not_found"
	InvalidArgument ErrorKind = "invalid_argument"
)

// Error is the adapter error surface consumed by the legacy host. It keeps the
// two distinctions the SDK can express: "not logged in" and "send outcome
// unknown".
type Error struct {
	Kind           ErrorKind
	NotLoggedIn    bool
	OutcomeUnknown bool
	Reason         string
	Err            error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Reason != "" {
		return e.Reason
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Kind)
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Backend is implemented by an adapter that supports the legacy plugin ABI.
// LoginStatus returns a zero account and nil error when the account is simply
// logged out; transport failures return an *Error.
type Backend interface {
	LoginStatus(ctx context.Context) (Account, error)
	SendText(ctx context.Context, target, text string, mentions []string) (Receipt, error)
	SendQuote(ctx context.Context, target, text string, quote Quote) (Receipt, error)
	SendImage(ctx context.Context, target string, data []byte, name string) (Receipt, error)
	DownloadImage(ctx context.Context, request ImageRequest) ([]byte, error)
	DescribeTarget(target string) TargetInfo
}
