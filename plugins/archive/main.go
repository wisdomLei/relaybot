// Command archive is the 史官 plugin. It archives tagged images per
// conversation and renders matching history as one tall image.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	sdkmessage "github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"

	"relaybot/internal/domain"
	"relaybot/adapters/wechat/media"
)

const (
	pluginID      = "archive"
	pluginName    = "史官插件"
	pluginVersion = "1.2.4"
	maxQuoteBytes = 20 << 20
	// queryBatchSize is the most entries rendered into one history image.
	queryBatchSize = 40
)

// Archive implements the keyword, command and admin surfaces of 史官.
type Archive struct {
	*plugin.Base

	storeMu sync.Mutex
	store   *Store
}

func New() *Archive { return &Archive{Base: plugin.NewBase()} }

func (*Archive) Metadata() plugin.Metadata {
	return plugin.Metadata{
		ID: pluginID, Name: pluginName, Description: "按群聊归档带标签的图片，并渲染历史长图",
		Author: "relaybot", Version: pluginVersion,
	}
}

func (*Archive) Capabilities() []capability.Spec {
	return []capability.Spec{
		{Name: domain.CapabilityKeyword, Description: "查询或提交史官记录", InputType: "application/json", OutputType: "application/json"},
		{Name: domain.CapabilityAdmin, Description: "史官控制台浏览与删除", InputType: "application/json", OutputType: "application/json"},
	}
}

func (a *Archive) OnCapability(ctx context.Context, request capability.Request) (capability.Result, error) {
	switch request.Name {
	case domain.CapabilityKeyword:
		return a.handleKeyword(ctx, request.Payload)
	case domain.CapabilityAdmin:
		return a.handleAdmin(ctx, request.Payload)
	default:
		return capability.Result{}, nil
	}
}

func (a *Archive) archiveStore() (*Store, error) {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	if a.store != nil {
		return a.store, nil
	}
	if a.Host == nil || a.Host.Data == nil {
		return nil, errors.New("史官存储不可用")
	}
	store, err := OpenStore(a.Host.Data)
	if err != nil {
		return nil, err
	}
	a.store = store
	return store, nil
}

func (a *Archive) handleKeyword(ctx context.Context, payload []byte) (capability.Result, error) {
	var request domain.KeywordRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		return replyResult("史官无法解析这条请求。")
	}
	store, err := a.archiveStore()
	if err != nil {
		return replyResult("史官存储暂时不可用，请稍后再试。")
	}
	scope := strings.TrimSpace(request.Conversation.ID)
	if scope == "" {
		scope = strings.TrimSpace(request.Sender.ID)
	}
	if scope == "" {
		return replyResult("史官无法判断当前会话。")
	}
	chatType := request.Conversation.ChatType
	if chatType == "" {
		chatType = domain.ChatPrivate
	}
	scopeTitle := nonEmpty(strings.TrimSpace(request.Conversation.Title),
		a.scopeTitle(ctx, scope, chatType))
	args := strings.TrimSpace(request.Arguments)

	switch {
	case args == "":
		return replyResult("用法：\n史官 <标签> —— 查询当前群库并生成历史长图\n史官 记录 <标签...> —— 引用图片提交记录，等待管理员审批")
	case isRecordCommand(args):
		return a.recordPending(ctx, store, request, scope, chatType, scopeTitle, args)
	default:
		return a.queryHistory(ctx, store, request, scope, args)
	}
}

func (a *Archive) recordPending(ctx context.Context, store *Store, request domain.KeywordRequest, scope, chatType, scopeTitle, args string) (capability.Result, error) {
	tags, err := parseTags(strings.TrimPrefix(strings.TrimSpace(args), "记录"))
	if err != nil {
		return replyResult("标签无效：" + err.Error())
	}
	image, err := a.downloadQuoted(ctx, request.Message.Raw)
	if err != nil {
		var sdkErr *sdk.Error
		if errors.As(err, &sdkErr) && sdkErr.Category == sdk.CategoryNotFound {
			return replyResult("请引用一张图片再发送「史官 记录 <标签>」。")
		}
		return replyResult("读取引用的图片失败：" + publicError(err) + "\n请确认引用的是图片后再发送「史官 记录 <标签>」。")
	}
	normalized, err := NormalizeImage(image)
	if err != nil {
		return replyResult("引用内容不是有效图片：" + err.Error())
	}
	entry := Entry{
		ID: newEntryID(), Scope: scope, ChatType: chatType, ScopeTitle: scopeTitle,
		Tags: tags, Status: statusPending,
		SenderID: request.Sender.ID, SenderName: request.Sender.Name,
		SourceID: request.Message.ID, ImageType: "image/png", CreatedAt: time.Now(),
	}
	thumb, _ := MakeThumbnail(normalized, thumbMaxSide)
	if err := store.Add(entry, normalized, thumb); err != nil {
		return replyResult("记录失败：" + err.Error())
	}
	return replyResult(fmt.Sprintf("已提交审批记录 #%s", entry.ID))
}

func (a *Archive) queryHistory(ctx context.Context, store *Store, request domain.KeywordRequest, scope, args string) (capability.Result, error) {
	tags, err := parseTags(args)
	if err != nil {
		return replyResult("标签无效：" + err.Error())
	}
	entries := store.Query(scope, tags)
	if len(entries) == 0 {
		return replyResult("没有记录")
	}
	target := strings.TrimSpace(request.Conversation.ID)
	if target == "" {
		target = scope
	}
	if a.Host == nil || a.Host.Messages == nil {
		return replyResult("史官无法发送图片。")
	}
	stamp := time.Now().Format("20060102-150405")
	page := 0
	for start := 0; start < len(entries); {
		end := start + queryBatchSize
		if end > len(entries) {
			end = len(entries)
		}
		batch := entries[start:end]
		rendered, drawn, err := RenderEntries(tags, batch, func(index int) ([]byte, error) {
			data, _, err := store.Image(batch[index].ID)
			return data, err
		})
		if err != nil {
			return replyResult("生成历史图片失败：" + err.Error())
		}
		page++
		_, err = a.Host.Messages.SendMedia(ctx, target, sdkmessage.Upload{
			Type:   sdkmessage.TypeImage,
			Name:   fmt.Sprintf("shiguan-%s-%02d.png", stamp, page),
			Size:   int64(len(rendered)),
			Reader: bytes.NewReader(rendered),
		})
		if err != nil {
			return replyResult("发送历史图片失败：" + publicError(err))
		}
		if drawn <= 0 {
			break
		}
		start += drawn
	}
	return silentResult()
}

func (a *Archive) downloadQuoted(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 {
		return nil, media.ErrNoQuote
	}
	if a.Host == nil || a.Host.Messages == nil {
		return nil, errors.New("宿主不支持图片下载")
	}
	message := quotedDownloadMessage(raw)
	reader, err := a.Host.Messages.Download(ctx, message)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxQuoteBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("图片为空")
	}
	if len(data) > maxQuoteBytes {
		return nil, errors.New("图片过大")
	}
	return data, nil
}

// quotedDownloadMessage builds the message passed to Host.Messages.Download.
// The SDK's wire conversion rejects messages without a timestamp, so a zero
// value here would fail before the host ever sees the raw payload.
func quotedDownloadMessage(raw json.RawMessage) sdkmessage.Message {
	return sdkmessage.Message{
		Raw:       []byte(raw),
		Type:      sdkmessage.TypeImage,
		Timestamp: time.Now(),
	}
}

func (a *Archive) scopeTitle(ctx context.Context, scope, chatType string) string {
	if chatType != domain.ChatGroup || a.Host == nil || a.Host.Rooms == nil {
		return ""
	}
	room, err := a.Host.Rooms.Get(ctx, scope)
	if err != nil || room == nil {
		return ""
	}
	return strings.TrimSpace(room.Name)
}

func isRecordCommand(args string) bool {
	args = strings.TrimSpace(args)
	if args == "记录" {
		return true
	}
	if !strings.HasPrefix(args, "记录") {
		return false
	}
	rest := args[len("记录"):]
	return rest != "" && (rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n')
}

func parseTags(value string) ([]string, error) {
	fields := strings.Fields(value)
	tags := make([]string, 0, len(fields))
	seen := make(map[string]bool)
	for _, field := range fields {
		tag := strings.TrimSpace(strings.TrimPrefix(field, "#"))
		if tag == "" {
			continue
		}
		if len([]rune(tag)) > 32 {
			return nil, fmt.Errorf("单个标签不能超过 32 个字符")
		}
		lower := strings.ToLower(tag)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		tags = append(tags, lower)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("至少需要一个标签")
	}
	if len(tags) > 16 {
		return nil, fmt.Errorf("标签不能超过 16 个")
	}
	return tags, nil
}

func replyResult(text string) (capability.Result, error) {
	payload, err := json.Marshal(domain.Decision{Action: "reply", Text: text, Quote: true})
	if err != nil {
		return capability.Result{}, err
	}
	return capability.Result{ContentType: "application/json", Payload: payload}, nil
}

func silentResult() (capability.Result, error) {
	payload, err := json.Marshal(domain.Decision{Action: "silent"})
	if err != nil {
		return capability.Result{}, err
	}
	return capability.Result{ContentType: "application/json", Payload: payload}, nil
}

func publicError(err error) string {
	if err == nil {
		return ""
	}
	var sdkErr *sdk.Error
	if errors.As(err, &sdkErr) && sdkErr.Reason != "" {
		return sdkErr.Reason
	}
	return "请稍后再试"
}

func main() { plugin.Serve(New()) }
