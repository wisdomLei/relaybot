package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golemwx/sdk/command"
	sdkmessage "github.com/golemwx/sdk/message"

	"relaybot/internal/domain"
)

// Commands declares the /sg command tree. Every node is owner-only.
func (*Archive) Commands() any { return &Commands{} }

type Commands struct {
	SG SGCommands `cmd:"" name:"sg" scope:"owner" help:"史官管理（管理员）"`
}

type SGCommands struct {
	Add  SGAddCommand  `cmd:"" name:"add" help:"引用图片并携带标签，直接入库"`
	List SGListCommand `cmd:"" name:"list" help:"查看待审批记录"`
	Yes  SGYesCommand  `cmd:"" name:"y" help:"同意待审批记录"`
	No   SGNoCommand   `cmd:"" name:"n" help:"拒绝待审批记录"`
}

type SGAddCommand struct {
	Tags []string `arg:"" name:"tags" help:"一个或多个标签"`
}

type SGListCommand struct {
	All bool `short:"a" name:"all" help:"查看所有群聊"`
}

type SGYesCommand struct {
	All    bool   `short:"a" name:"all" help:"同意当前群全部待审批记录"`
	Target string `arg:"" optional:"" name:"target" help:"记录编号或标签"`
}

type SGNoCommand struct {
	All    bool   `short:"a" name:"all" help:"拒绝当前群全部待审批记录"`
	Target string `arg:"" optional:"" name:"target" help:"记录编号或标签"`
}

func (c SGAddCommand) Run(ctx context.Context, a *Archive, reply command.Reply) error {
	scope, chatType, actor, message, err := commandContext(ctx)
	if err != nil {
		return reply.Text(ctx, err.Error())
	}
	store, err := a.archiveStore()
	if err != nil {
		return reply.Text(ctx, "史官存储暂时不可用，请稍后再试。")
	}
	tags, err := parseTags(strings.Join(c.Tags, " "))
	if err != nil {
		return reply.Text(ctx, "标签无效："+err.Error())
	}
	image, err := a.downloadQuoted(ctx, message.Raw)
	if err != nil {
		return reply.Text(ctx, "请引用一张图片再发送 /sg add <标签...>。")
	}
	normalized, err := NormalizeImage(image)
	if err != nil {
		return reply.Text(ctx, "引用内容不是有效图片："+err.Error())
	}
	title := a.scopeTitle(ctx, scope, chatType)
	entry := Entry{
		ID: newEntryID(), Scope: scope, ChatType: chatType, ScopeTitle: title,
		Tags: tags, Status: statusApproved,
		SenderID: messageSenderID(message), SenderName: actor,
		SourceID: messageID(message), ImageType: "image/png", CreatedAt: time.Now(),
		DecidedAt: time.Now(), DecidedBy: actor,
	}
	thumb, _ := MakeThumbnail(normalized, thumbMaxSide)
	if err := store.Add(entry, normalized, thumb); err != nil {
		return reply.Text(ctx, "入库失败："+err.Error())
	}
	return reply.Text(ctx, fmt.Sprintf("入库成功 #%s", entry.ID))
}

func (c SGListCommand) Run(ctx context.Context, a *Archive, reply command.Reply) error {
	scope, _, _, _, err := commandContext(ctx)
	if err != nil {
		return reply.Text(ctx, err.Error())
	}
	store, err := a.archiveStore()
	if err != nil {
		return reply.Text(ctx, "史官存储暂时不可用，请稍后再试。")
	}
	if c.All {
		scope = ""
	}
	entries := store.Pending(scope)
	if len(entries) == 0 {
		return reply.Text(ctx, "当前没有待审批记录。")
	}
	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("待审批记录（%d 条）：\n", len(entries)))
	for index, entry := range entries {
		if index >= 20 {
			builder.WriteString(fmt.Sprintf("……还有 %d 条", len(entries)-index))
			break
		}
		where := ""
		if c.All {
			where = " [" + entry.Scope + "]"
		}
		builder.WriteString(fmt.Sprintf("#%s%s %s · %s · %s\n",
			entry.ID, where, strings.Join(entry.Tags, " / "),
			nonEmpty(entry.SenderName, entry.SenderID), entry.CreatedAt.Local().Format("01-02 15:04")))
	}
	builder.WriteString("用 /sg y <编号> 同意，或 /sg n <编号> 拒绝。")
	return reply.Text(ctx, strings.TrimSpace(builder.String()))
}

func (c SGYesCommand) Run(ctx context.Context, a *Archive, reply command.Reply) error {
	return decide(ctx, a, reply, c.All, c.Target, true)
}

func (c SGNoCommand) Run(ctx context.Context, a *Archive, reply command.Reply) error {
	return decide(ctx, a, reply, c.All, c.Target, false)
}

func decide(ctx context.Context, a *Archive, reply command.Reply, all bool, target string, approve bool) error {
	scope, _, actor, _, err := commandContext(ctx)
	if err != nil {
		return reply.Text(ctx, err.Error())
	}
	store, err := a.archiveStore()
	if err != nil {
		return reply.Text(ctx, "史官存储暂时不可用，请稍后再试。")
	}
	selected, err := selectPending(store, scope, all, target)
	if err != nil {
		return reply.Text(ctx, err.Error())
	}
	result := statusApproved
	verb := "同意"
	if !approve {
		result = statusRejected
		verb = "拒绝"
	}
	ids := make([]string, 0, len(selected))
	for _, entry := range selected {
		if _, err := store.Decide(entry.ID, result, actor); err != nil {
			return reply.Text(ctx, fmt.Sprintf("处理 #%s 失败：%v", entry.ID, err))
		}
		ids = append(ids, "#"+entry.ID)
	}
	return reply.Text(ctx, fmt.Sprintf("已%s %d 条记录：%s", verb, len(ids), strings.Join(ids, "、")))
}

func selectPending(store *Store, scope string, all bool, target string) ([]Entry, error) {
	target = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(target), "#"))
	if all {
		entries := store.Pending(scope)
		if len(entries) == 0 {
			return nil, fmt.Errorf("当前群没有待审批记录。")
		}
		return entries, nil
	}
	if target == "" {
		entries := store.Pending(scope)
		if len(entries) == 0 {
			return nil, fmt.Errorf("当前群没有待审批记录。")
		}
		return entries[len(entries)-1:], nil
	}
	if entry, ok := store.Get(target); ok {
		if entry.Scope != scope {
			return nil, fmt.Errorf("记录 #%s 不属于当前群聊。", target)
		}
		if entry.Status != statusPending {
			return nil, fmt.Errorf("记录 #%s 不是待审批状态。", target)
		}
		return []Entry{entry}, nil
	}
	tags := normalizeTags(strings.Fields(target))
	matches := make([]Entry, 0)
	for _, entry := range store.Pending(scope) {
		if containsAll(entry.Tags, tags) {
			matches = append(matches, entry)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("没有找到编号或标签匹配「%s」的待审批记录。", target)
	}
	return matches, nil
}

func commandContext(ctx context.Context) (scope, chatType, actor string, message *sdkmessage.Message, err error) {
	invocation, ok := command.InvocationFromContext(ctx)
	if !ok || invocation.Message == nil {
		return "", "", "", nil, fmt.Errorf("无法读取消息上下文。")
	}
	message = invocation.Message
	scope = strings.TrimSpace(message.Sender.Username)
	if scope == "" {
		return "", "", "", nil, fmt.Errorf("无法判断当前会话。")
	}
	chatType = domain.ChatPrivate
	if strings.Contains(scope, "@chatroom") {
		chatType = domain.ChatGroup
	}
	actor = message.Sender.Nickname
	if message.Member != nil {
		actor = nonEmpty(message.Member.DisplayName, message.Member.Nickname, message.Member.Username)
	}
	actor = nonEmpty(actor, message.Sender.Username)
	return scope, chatType, actor, message, nil
}

func messageSenderID(message *sdkmessage.Message) string {
	if message == nil {
		return ""
	}
	if message.Member != nil && message.Member.Username != "" {
		return message.Member.Username
	}
	return message.Sender.Username
}

func messageID(message *sdkmessage.Message) string {
	if message == nil || message.ID == 0 {
		return ""
	}
	return fmt.Sprintf("%d", message.ID)
}

func nonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
